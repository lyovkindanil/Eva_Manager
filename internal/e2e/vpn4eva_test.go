package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	xraypanel "github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// EnvVPN4EvaBench — путь к vpn4eva-bench из репозитория клиента
// (core/cmd/vpn4eva-bench). Это настоящий движок VPN4Eva: тот же разбор
// ссылки, тот же пропатченный sing-box, что в приложении, только вместо
// TUN — локальный SOCKS. Репозиторий клиента приватный, поэтому в CI
// панели теста нет; собрать локально:
//
//	cd vpn4eva/core
//	export GOWORK="$(GOWORK=off go run ./tools/singbox-patch)"
//	go build -tags "$(cat ../build/TAGS)" -o /tmp/vpn4eva-bench ./cmd/vpn4eva-bench
const EnvVPN4EvaBench = "EVA_TEST_VPN4EVA_BENCH"

// TestVPN4EvaClient — ссылку панели открывает сам клиент VPN4Eva и
// прогоняет через Xray панели HTTP-запросы. Проверяет то, чего не видит
// TestLinkToConnection (там клиент — второй Xray): рукопожатие Reality
// с X25519MLKEM768 из пропатченного sing-box и разбор ссылки целиком, с
// настройками по умолчанию.
func TestVPN4EvaClient(t *testing.T) {
	xrayBin := os.Getenv(xraypanel.EnvXrayBin)
	bench := os.Getenv(EnvVPN4EvaBench)
	if xrayBin == "" || bench == "" {
		t.Skipf("нужны %s и %s", xraypanel.EnvXrayBin, EnvVPN4EvaBench)
	}
	reality := func(encryption bool) func(t *testing.T) inbound.Inbound {
		return func(t *testing.T) inbound.Inbound {
			dest, destAddr := fakeDest(t, "e2e.test")
			t.Cleanup(func() { dest.Close() })
			in, err := inbound.NewVLESSReality(store.NewID(), "node", "E2E", freePort(t), "127.0.0.1", destAddr)
			if err != nil {
				t.Fatal(err)
			}
			in.Reality.ServerNames = []string{"e2e.test"}
			if encryption {
				if err := in.EnableEncryption("native", "0rtt", 600, ""); err != nil {
					t.Fatal(err)
				}
			}
			return in
		}
	}
	hysteria := func(obfs bool) func(t *testing.T) inbound.Inbound {
		return func(t *testing.T) inbound.Inbound {
			in, err := inbound.NewHysteria2(store.NewID(), "node", "E2E", freeUDPPort(t), "127.0.0.1", false, obfs, "")
			if err != nil {
				t.Fatal(err)
			}
			return in
		}
	}
	vlessTLS := func(transport string) func(t *testing.T) inbound.Inbound {
		return func(t *testing.T) inbound.Inbound {
			in, err := inbound.NewVLESSTLS(store.NewID(), "node", "E2E", freePort(t), "127.0.0.1", transport, false)
			if err != nil {
				t.Fatal(err)
			}
			return in
		}
	}
	t.Run("reality", func(t *testing.T) { vpn4evaClient(t, xrayBin, bench, reality(false)) })
	t.Run("reality+encryption", func(t *testing.T) { vpn4evaClient(t, xrayBin, bench, reality(true)) })
	t.Run("hysteria2", func(t *testing.T) { vpn4evaClient(t, xrayBin, bench, hysteria(false)) })
	t.Run("hysteria2+salamander", func(t *testing.T) { vpn4evaClient(t, xrayBin, bench, hysteria(true)) })
	for _, tr := range []string{inbound.TransportTCP, inbound.TransportWS, inbound.TransportGRPC} {
		t.Run("vless-tls-"+tr, func(t *testing.T) { vpn4evaClient(t, xrayBin, bench, vlessTLS(tr)) })
	}
}

func vpn4evaClient(t *testing.T, xrayBin, bench string, mk func(t *testing.T) inbound.Inbound) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	in := mk(t)
	apiAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))
	cfg, err := inbound.BuildConfig(apiAddr, []inbound.Inbound{in})
	if err != nil {
		t.Fatal(err)
	}
	cfg = allowPrivate(t, cfg)
	proc := xraypanel.NewProcess(xrayBin, filepath.Join(t.TempDir(), "xray", "config.json"))
	if err := proc.Start(ctx, cfg); err != nil {
		t.Fatalf("xray: %v", err)
	}
	t.Cleanup(func() { _ = proc.Stop() })
	api, err := xraypanel.Dial(apiAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	userID, uuid := store.NewID(), store.NewUUID()
	if err := api.AddUser(ctx, in.Tag(), in.UserProtocol(), userID, uuid); err != nil {
		t.Fatalf("пользователь в ядро: %v", err)
	}
	link, err := in.Link(uuid, "тест · E2E")
	if err != nil {
		t.Fatal(err)
	}

	// Цель — по имени: VPN4Eva шлёт частные IP мимо туннеля, а имя
	// (socks5h) уходит на сервер и резолвится там.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("eva-e2e-ok"))
	}))
	defer target.Close()
	targetURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)

	profile := map[string]string{"server": link}
	if c := in.Certs(); c != nil {
		// Самоподписанный сертификат: приложение запоминает его ключ при
		// первом подключении (cert_pin профиля). Без отпечатка клиент
		// сертификат не принимает — проверка в ссылке не отключена.
		// gRPC повторяет неудачное рукопожатие до таймаута: хватит 15 секунд.
		short, cancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := runBench(short, bench, profile, targetURL)
		cancel()
		if err == nil && res.ok() {
			t.Fatal("клиент принял самоподписанный сертификат без отпечатка")
		}
		pin, err := c.KeyPinSHA256()
		if err != nil {
			t.Fatal(err)
		}
		profile["cert_pin"] = pin
	}
	res, err := runBench(ctx, bench, profile, targetURL)
	if err != nil {
		t.Fatalf("vpn4eva-bench: %v\nxray:\n%s", err, proc.Logs())
	}
	if !res.ok() {
		t.Fatalf("ошибки через туннель: %s\nxray:\n%s", res.out, proc.Logs())
	}
	// Трафик в ядре под email = id — запросы шли через сервер панели.
	traffic, err := api.UserTraffic(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if tt := traffic[userID]; tt.Downlink == 0 {
		t.Fatalf("ядро не видело трафика пользователя: %+v", traffic)
	}
}

type benchResult struct {
	Results []struct {
		Name   string
		Stats  struct{ N, Failed int }
		Errors map[string]int
	}
	out []byte
}

// ok — была серия запросов через туннель, и все дошли.
func (r benchResult) ok() bool {
	found := false
	for _, s := range r.Results {
		if !strings.HasPrefix(s.Name, "HTTP через") {
			continue
		}
		if s.Stats.N == 0 || s.Stats.Failed != 0 {
			return false
		}
		found = true
	}
	return found
}

// runBench прогоняет vpn4eva-bench с профилем prof (поля profile.json
// приложения).
func runBench(ctx context.Context, bench string, prof map[string]string, targetURL string) (benchResult, error) {
	var res benchResult
	raw, _ := json.Marshal(prof)
	dir, err := os.MkdirTemp("", "vpn4eva-profile")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return res, err
	}
	out, err := exec.CommandContext(ctx, bench, "-c", path, "-n", "5", "-url", targetURL, "-json").Output()
	res.out = out
	if err != nil {
		return res, fmt.Errorf("%w\n%s", err, out)
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return res, fmt.Errorf("вывод: %w\n%s", err, out)
	}
	return res, nil
}
