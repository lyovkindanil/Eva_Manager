package e2e

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/db"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	vpnparser "github.com/lyovkindanil/Eva_Manager/internal/testutil/vpn4eva/profile"
	xraypanel "github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// TestAgent — главный сквозной тест этапа 4: панель и настоящий агент
// (`eva-manager agent` отдельным процессом со своим Xray) на «другом
// сервере». Панель добавляет сервер, агент запускается с её ключом,
// получает инбаунд и пользователя, клиент подключается по ссылке из
// подписки (адрес — сервера агента), трафик доходит до счётчика
// пользователя в базе панели. Выключенный пользователь с агента убирается.
func TestAgent(t *testing.T) {
	xrayBin := os.Getenv(xraypanel.EnvXrayBin)
	if xrayBin == "" {
		t.Skipf("нужен %s", xraypanel.EnvXrayBin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "eva-manager")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/eva-manager").CombinedOutput(); err != nil {
		t.Fatalf("сборка eva-manager: %v\n%s", err, out)
	}

	// Панель: база, ключ панели, сервер «NL» = агент на 127.0.0.1.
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

	// Агент — как после install.sh: ключ из команды установки.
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
	var agentLog strings.Builder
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

	// Агент отвечает панели (и только ей).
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
	if s := remotes.State(nl.ID); !s.Online || s.Agent == nil || !s.Agent.Xray.Running {
		t.Fatalf("состояние агента: %+v", s)
	}

	// Инбаунд на сервере NL и два пользователя: панель присылает их агенту.
	dest, destAddr := fakeDest(t, "e2e.test")
	defer dest.Close()
	in, err := inbound.NewVLESSReality(store.NewID(), nl.ID, "NL-1", freePort(t), nl.Address, destAddr)
	if err != nil {
		t.Fatal(err)
	}
	in.Reality.ServerNames = []string{"e2e.test"}
	if err := st.CreateInbound(ctx, in); err != nil {
		t.Fatal(err)
	}
	danil, err := st.CreateUser(ctx, "", "данил", "", 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	boris, err := st.CreateUser(ctx, "", "boris", "", 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pn.ApplyConfig(ctx); err != nil {
		t.Fatalf("применение на сервере NL: %v", err)
	}

	// Ссылка — та, что в подписке: из базы панели, с адресом сервера NL.
	ins, err := st.UserInbounds(ctx, danil.ID)
	if err != nil || len(ins) != 1 {
		t.Fatalf("инбаунды пользователя: %v %v", err, ins)
	}
	link, err := ins[0].Link(danil.UUID, danil.Name+" · "+ins[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	v, err := vpnparser.ParseVLESS(link)
	if err != nil {
		t.Fatalf("парсер VPN4Eva отверг ссылку: %v", err)
	}
	if v.Server != "127.0.0.1" || v.Port != uint16(in.Port) {
		t.Fatalf("адрес в ссылке: %+v", v)
	}

	// Клиент по ссылке: агент блокирует частные адреса (боевой конфиг),
	// поэтому цель — 127.0.0.1 не откроется, но рукопожатие Reality и
	// пользователь VLESS проверяются, и запрос попадает в счётчик
	// пользователя.
	socks := startClient(t, ctx, xrayBin, v)
	connect := func() error {
		c := &http.Client{
			Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: socks})},
			Timeout:   5 * time.Second,
		}
		resp, err := c.Get("http://127.0.0.1:9/" + strings.Repeat("x", 2000))
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	_ = connect()

	// Трафик: агент → панель → счётчик пользователя (несколько тиков —
	// Xray отдаёт статистику не мгновенно).
	var used int64
	for i := 0; i < 20 && used == 0; i++ {
		if err := pn.CollectOnce(ctx); err != nil {
			t.Fatalf("сбор трафика: %v", err)
		}
		u, _ := st.UserByID(ctx, danil.ID)
		used = u.TrafficUsed
		if used == 0 {
			_ = connect()
			time.Sleep(300 * time.Millisecond)
		}
	}
	if used == 0 {
		t.Fatal("трафик пользователя с сервера NL не дошёл до панели")
	}
	n, _ := st.NodeByID(ctx, nl.ID)
	if n.TrafficUsed < used || n.TrafficAck == "" {
		t.Errorf("сервер NL: трафик %d, порция %q", n.TrafficUsed, n.TrafficAck)
	}

	// Hysteria2 на том же сервере: тот же Xray агента, тот же учёт.
	hy, err := inbound.NewHysteria2(store.NewID(), nl.ID, "NL-HY", freeUDPPort(t), nl.Address, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateInbound(ctx, hy); err != nil {
		t.Fatal(err)
	}
	if err := pn.ApplyConfig(ctx); err != nil {
		t.Fatalf("применение NL-HY: %v", err)
	}
	hyLink, err := hy.Link(danil.UUID, danil.Name+" · "+hy.Name)
	if err != nil {
		t.Fatal(err)
	}
	hySocks := startHysteriaClient(t, ctx, xrayBin, hyLink)
	viaHY := func() {
		c := &http.Client{
			Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: hySocks})},
			Timeout:   5 * time.Second,
		}
		if resp, err := c.Get("http://127.0.0.1:9/" + strings.Repeat("y", 2000)); err == nil {
			resp.Body.Close()
		}
	}
	before := used
	for i := 0; i < 20 && used == before; i++ {
		viaHY()
		if err := pn.CollectOnce(ctx); err != nil {
			t.Fatalf("сбор трафика: %v", err)
		}
		u, _ := st.UserByID(ctx, danil.ID)
		used = u.TrafficUsed
		if used == before {
			time.Sleep(300 * time.Millisecond)
		}
	}
	if used == before {
		t.Fatal("трафик Hysteria2 с сервера NL не дошёл до панели")
	}

	// Дополнительный конфиг администратора доходит до Xray агента.
	if err := st.SetSetting(ctx, store.SettingXrayCustom, `{"outbounds": [{"tag": "warp-e2e", "protocol": "freedom"}]}`); err != nil {
		t.Fatal(err)
	}
	if err := pn.ApplyConfig(ctx); err != nil {
		t.Fatalf("применение дополнения: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(agentDir, "xray", "config.json")); err != nil || !strings.Contains(string(b), "warp-e2e") {
		t.Fatalf("дополнение не в конфиге агента: %v", err)
	}

	// Состояние на диске агента: без панели сервер знает пользователей.
	var saved node.State
	b, err := os.ReadFile(filepath.Join(agentDir, "agent-state.json"))
	if err != nil || json.Unmarshal(b, &saved) != nil || len(saved.Users[in.ID]) != 2 {
		t.Fatalf("состояние агента на диске: %v %s", err, b)
	}
	if fi, err := os.Stat(filepath.Join(agentDir, "agent-state.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("права agent-state.json: %v %v", err, fi.Mode())
	}

	// Настоящий клиент VPN4Eva (если собран vpn4eva-bench) по ссылкам
	// сервера NL: Reality и Reality + VLESS Encryption. Цель за туннелем
	// агент блокирует (частная сеть), поэтому успех — трафик пользователя,
	// дошедший от агента до панели.
	if bench := os.Getenv(EnvVPN4EvaBench); bench != "" {
		enc, err := inbound.NewVLESSReality(store.NewID(), nl.ID, "NL-PQ", freePort(t), nl.Address, destAddr)
		if err != nil {
			t.Fatal(err)
		}
		enc.Reality.ServerNames = []string{"e2e.test"}
		if err := enc.EnableEncryption("native", "0rtt", 600, ""); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateInbound(ctx, enc); err != nil {
			t.Fatal(err)
		}
		if err := pn.ApplyConfig(ctx); err != nil {
			t.Fatalf("применение NL-PQ: %v", err)
		}
		for _, ib := range []inbound.Inbound{in, enc, hy} {
			link, err := ib.Link(danil.UUID, "VPN4Eva · "+ib.Name)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := st.UserByID(ctx, danil.ID)
			profile := map[string]string{"server": link}
			if ib.Hysteria != nil {
				// Отпечаток, который приложение запоминает при первом подключении.
				profile["cert_pin"], _ = ib.Hysteria.KeyPinSHA256()
			}
			prof, _ := json.Marshal(profile)
			profPath := filepath.Join(t.TempDir(), "profile.json")
			if err := os.WriteFile(profPath, prof, 0o600); err != nil {
				t.Fatal(err)
			}
			out, _ := exec.CommandContext(ctx, bench, "-c", profPath, "-n", "1", "-url", "http://localhost:9/", "-json").CombinedOutput()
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
			t.Logf("VPN4Eva → агент (%s): +%d байт в панели", ib.Name, after.TrafficUsed-before.TrafficUsed)
		}
	}

	// Выключенный пользователь убран с сервера NL.
	if err := st.SetUserDisabled(ctx, boris.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := pn.SyncUsers(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(agentDir, "agent-state.json"))
	_ = json.Unmarshal(b, &saved)
	if us := saved.Users[in.ID]; len(us) != 1 || us[0].ID != danil.ID {
		t.Fatalf("пользователи на сервере NL: %+v", us)
	}

	// Чужая панель агенту не нужна: другой ключ панели — отказ.
	other := &panel.Remotes{Store: st, Cert: mustOtherCert(t)}
	if err := other.Push(ctx, nl); err == nil {
		t.Error("агент принял чужую панель")
	}
}

// startClient — клиентский Xray (socks → VLESS Reality) по разобранной
// ссылке; адрес socks.
func startClient(t *testing.T, ctx context.Context, xrayBin string, v *vpnparser.VLESS) string {
	t.Helper()
	port := freePort(t)
	cfg := map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"tag": "socks-in", "listen": "127.0.0.1", "port": port,
			"protocol": "socks", "settings": map[string]any{"udp": false},
		}},
		"outbounds": []any{map[string]any{
			"tag": "proxy", "protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": v.Server, "port": v.Port,
				"users": []any{map[string]any{"id": v.UUID, "encryption": "none", "flow": v.Flow}},
			}}},
			"streamSettings": map[string]any{
				"network": "tcp", "security": "reality",
				"realitySettings": map[string]any{
					"serverName": v.SNI, "publicKey": v.PublicKey, "shortId": v.ShortID, "fingerprint": v.Fingerprint,
				},
			},
		}},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := xraypanel.NewProcess(xrayBin, filepath.Join(t.TempDir(), "client", "config.json"))
	if err := p.Start(ctx, raw); err != nil {
		t.Fatalf("клиентский xray: %v", err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

func mustOtherCert(t *testing.T) tls.Certificate {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := node.Certificate(priv, "other")
	if err != nil {
		t.Fatal(err)
	}
	return c
}
