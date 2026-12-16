package e2e

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/acme/acmetest"
	"github.com/lyovkindanil/Eva_Manager/internal/db"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	xraypanel "github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// TestAgentLetsEncrypt — инбаунды VLESS TLS (WebSocket) и Hysteria2 с
// сертификатом Let's Encrypt на сервере агента. Центр — Pebble (тестовый
// ACME от Let's Encrypt) с настоящей проверкой HTTP-01: агент сам
// получает сертификат, пока его нет — инбаунды не в конфиге, после —
// Xray отдаёт его по TLS, а VPN4Eva (если собран vpn4eva-bench)
// подключается по ссылкам без отпечатка, проверяя сертификат по корню
// центра.
func TestAgentLetsEncrypt(t *testing.T) {
	xrayBin := os.Getenv(xraypanel.EnvXrayBin)
	if xrayBin == "" {
		t.Skipf("нужен %s", xraypanel.EnvXrayBin)
	}
	pebble := acmetest.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "eva-manager")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/eva-manager").CombinedOutput(); err != nil {
		t.Fatalf("сборка eva-manager: %v\n%s", err, out)
	}
	d, err := db.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "eva.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	st := store.New(d)
	local, err := st.EnsureLocalNode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cert, pin, err := panel.LoadIdentity(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	key, err := node.NewKey(pin)
	if err != nil {
		t.Fatal(err)
	}
	agentPort := freePort(t)
	nl := store.Node{Name: "NL", Address: "127.0.0.1", AgentPort: agentPort, AgentKey: hex.EncodeToString(key.Seed[:])}
	if err := st.CreateNode(ctx, &nl); err != nil {
		t.Fatal(err)
	}
	remotes := &panel.Remotes{Store: st, Cert: cert}
	pn := &panel.Panel{Store: st, NodeID: local.ID, Remotes: remotes}

	agentDir := t.TempDir()
	cmd := exec.CommandContext(ctx, bin, "agent")
	cmd.Env = append(os.Environ(),
		"EVA_DATA_DIR="+agentDir,
		"EVA_XRAY_BIN="+xrayBin,
		"EVA_XRAY_API=127.0.0.1:"+strconv.Itoa(freePort(t)),
		"EVA_AWG_SOCKET_DIR="+t.TempDir(),
		"EVA_AGENT_LISTEN=127.0.0.1:"+strconv.Itoa(agentPort),
		"EVA_AGENT_KEY="+key.String(),
	)
	cmd.Env = append(cmd.Env, pebble.Env()...)
	var agentLog lockedLog
	cmd.Stdout, cmd.Stderr = &agentLog, &agentLog
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("журнал агента:\n%s", agentLog.String())
		}
	})
	var lastErr error
	for i := 0; i < 50; i++ {
		if lastErr = remotes.Push(ctx, nl); lastErr == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("агент не ответил: %v", lastErr)
	}

	// Домен — любой: DNS Pebble отвечает 127.0.0.1 на всё.
	const domain = "vpn.eva.test"
	ws, err := inbound.NewVLESSTLS(store.NewID(), nl.ID, "NL-WS", freePort(t), domain, inbound.TransportWS, true)
	if err != nil {
		t.Fatal(err)
	}
	hy, err := inbound.NewHysteria2(store.NewID(), nl.ID, "NL-HY", freeUDPPort(t), domain, true, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []inbound.Inbound{ws, hy} {
		if err := st.CreateInbound(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	danil, err := st.CreateUser(ctx, "", "данил", "", 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pn.ApplyConfig(ctx); err != nil {
		t.Fatalf("применение: %v", err)
	}

	// Агент выпускает сертификат сам и сообщает о нём в состоянии.
	var issued time.Time
	for i := 0; i < 60 && issued.IsZero(); i++ {
		if err := remotes.Push(ctx, nl); err != nil {
			t.Fatal(err)
		}
		if a := remotes.State(nl.ID).Agent; a != nil {
			for _, c := range a.Certs {
				if c.Domain == domain {
					issued = c.NotAfter
					if c.Error != "" {
						t.Fatalf("ошибка выпуска: %s", c.Error)
					}
				}
			}
		}
		if issued.IsZero() {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if issued.IsZero() {
		t.Fatalf("сертификат не выпущен: %+v", remotes.State(nl.ID).Agent)
	}

	// Xray агента отдаёт сертификат центра на домен (конфиг применяется
	// сразу после выпуска — подождём).
	var conn *tls.Conn
	for i := 0; i < 40; i++ {
		conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp",
			net.JoinHostPort("127.0.0.1", strconv.Itoa(ws.Port)),
			&tls.Config{ServerName: domain, RootCAs: pebble.Roots, NextProtos: []string{"http/1.1"}})
		if err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("TLS к VLESS TLS агента: %v", err)
	}
	conn.Close()
	b, _ := os.ReadFile(filepath.Join(agentDir, "xray", "config.json"))
	if !strings.Contains(string(b), ws.Tag()) || !strings.Contains(string(b), hy.Tag()) {
		t.Fatalf("инбаунды не в конфиге агента:\n%s", b)
	}

	bench := os.Getenv(EnvVPN4EvaBench)
	if bench == "" {
		t.Logf("без %s: подключение клиента не проверяется", EnvVPN4EvaBench)
		return
	}
	// VPN4Eva: ссылка как в подписке, только адрес — 127.0.0.1 (имя
	// vpn.eva.test клиенту не разрешить); sni остаётся доменом. Корень
	// Pebble — как системный (SSL_CERT_FILE), отпечатка в профиле нет.
	roots := pebble.RootsFile(t)
	for _, ib := range []inbound.Inbound{ws, hy} {
		link, err := ib.Link(danil.UUID, "VPN4Eva · "+ib.Name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(link, "pinSHA256") || strings.Contains(link, "insecure") {
			t.Fatalf("ссылка с Let's Encrypt не должна нести отпечаток: %s", link)
		}
		link = strings.Replace(link, "@"+domain+":", "@127.0.0.1:", 1)
		before, _ := st.UserByID(ctx, danil.ID)
		prof, _ := json.Marshal(map[string]string{"server": link})
		profPath := filepath.Join(t.TempDir(), "profile.json")
		if err := os.WriteFile(profPath, prof, 0o600); err != nil {
			t.Fatal(err)
		}
		bc := exec.CommandContext(ctx, bench, "-c", profPath, "-n", "1", "-url", "http://localhost:9/", "-json")
		bc.Env = append(os.Environ(), "SSL_CERT_FILE="+roots)
		out, _ := bc.CombinedOutput()
		var after *store.User
		for i := 0; i < 20; i++ {
			if err := pn.CollectOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if after, _ = st.UserByID(ctx, danil.ID); after.TrafficUsed > before.TrafficUsed {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if after.TrafficUsed <= before.TrafficUsed {
			t.Fatalf("VPN4Eva по ссылке %s: трафик не дошёл до панели\n%s", ib.Name, out)
		}
		t.Logf("VPN4Eva → агент (%s, Let's Encrypt): +%d байт в панели", ib.Name, after.TrafficUsed-before.TrafficUsed)
	}
}

// lockedLog — журнал процесса, который пишут две горутины (stdout, stderr).
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
