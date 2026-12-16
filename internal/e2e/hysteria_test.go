package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	vpnparser "github.com/lyovkindanil/Eva_Manager/internal/testutil/vpn4eva/profile"
	xraypanel "github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// TestHysteria2LinkToConnection — ссылка hysteria2:// панели разбирается
// парсером VPN4Eva, и по ней второй Xray (клиент, проверяющий сертификат
// по pinSHA256 из ссылки, как официальный клиент Hysteria) подключается к
// Xray панели. Трафик виден в статистике ядра под email = id.
func TestHysteria2LinkToConnection(t *testing.T) {
	xrayBin := os.Getenv(xraypanel.EnvXrayBin)
	if xrayBin == "" {
		t.Skipf("нужен %s", xraypanel.EnvXrayBin)
	}
	for _, obfs := range []bool{false, true} {
		name := "plain"
		if obfs {
			name = "salamander"
		}
		t.Run(name, func(t *testing.T) { hysteriaLinkToConnection(t, xrayBin, obfs) })
	}
}

func hysteriaLinkToConnection(t *testing.T, xrayBin string, obfs bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	port := freeUDPPort(t)
	in, err := inbound.NewHysteria2(store.NewID(), "node", "HY2", port, "127.0.0.1", false, obfs, "")
	if err != nil {
		t.Fatal(err)
	}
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

	link, err := in.Link(uuid, "тест · HY2")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := vpnparser.ParseServer(link)
	if err != nil {
		t.Fatalf("парсер VPN4Eva отверг ссылку панели: %v", err)
	}
	h := srv.Hysteria2
	switch {
	case h == nil:
		t.Fatalf("не hysteria2: %+v", srv)
	case srv.Host != "127.0.0.1" || int(srv.Port) != port || h.Password != uuid:
		t.Fatalf("адрес или пароль в ссылке: %+v %+v", srv, h)
	case h.Insecure:
		t.Fatalf("в ссылке insecure: VPN4Eva не проверил бы сертификат")
	case obfs && (h.Obfs != "salamander" || h.ObfsPassword != in.Hysteria.ObfsPassword):
		t.Fatalf("salamander в ссылке: %+v", h)
	case !obfs && h.Obfs != "":
		t.Fatalf("лишняя маскировка: %+v", h)
	}
	u, _ := url.Parse(link)
	pin := u.Query().Get("pinSHA256")
	if want, _ := in.Hysteria.PinSHA256(); pin != want {
		t.Fatalf("pinSHA256 %q, сертификат %q", pin, want)
	}

	socks := startHysteriaClient(t, ctx, xrayBin, link)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("eva-e2e-ok"))
	}))
	defer target.Close()
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: socks})},
		Timeout:   20 * time.Second,
	}
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("запрос через туннель: %v\nxray сервера:\n%s", err, proc.Logs())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "eva-e2e-ok" {
		t.Fatalf("ответ через туннель: %s %q", resp.Status, body)
	}
	traffic, err := api.UserTraffic(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if tt := traffic[userID]; tt.Uplink+tt.Downlink == 0 {
		t.Errorf("трафик пользователя не посчитан: %+v (весь: %+v)", tt, traffic)
	}
}

// startHysteriaClient — клиентский Xray (socks → Hysteria2) по ссылке
// hysteria2:// панели: поля — из парсера VPN4Eva, сертификат проверяется
// по pinSHA256 ссылки (как у официального клиента Hysteria). Адрес socks.
func startHysteriaClient(t *testing.T, ctx context.Context, xrayBin, link string) string {
	t.Helper()
	srv, err := vpnparser.ParseServer(link)
	if err != nil || srv.Hysteria2 == nil {
		t.Fatalf("парсер VPN4Eva: %v %+v", err, srv)
	}
	h := srv.Hysteria2
	u, _ := url.Parse(link)
	port := freePort(t)
	stream := map[string]any{
		"network":  "hysteria",
		"security": "tls",
		"tlsSettings": map[string]any{
			"serverName":           "eva.invalid",
			"alpn":                 []string{"h3"},
			"pinnedPeerCertSha256": u.Query().Get("pinSHA256"),
		},
		"hysteriaSettings": map[string]any{"version": 2, "auth": h.Password},
	}
	if h.Obfs != "" {
		stream["finalmask"] = map[string]any{"udp": []any{map[string]any{
			"type": "salamander", "settings": map[string]any{"password": h.ObfsPassword},
		}}}
	}
	cfg := map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"tag": "socks-in", "listen": "127.0.0.1", "port": port,
			"protocol": "socks", "settings": map[string]any{"udp": false},
		}},
		"outbounds": []any{map[string]any{
			"tag": "proxy", "protocol": "hysteria",
			"settings":       map[string]any{"version": 2, "address": srv.Host, "port": srv.Port},
			"streamSettings": stream,
		}},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := xraypanel.NewProcess(xrayBin, filepath.Join(t.TempDir(), "client-hy2", "config.json"))
	if err := p.Start(ctx, raw); err != nil {
		t.Fatalf("клиентский xray: %v", err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}
