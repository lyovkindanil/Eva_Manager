package e2e

import (
	"context"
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
	xraypanel "github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// TestXrayCustom — дополнительный конфиг администратора работает в
// настоящем Xray: его правило отправляет один сайт в его выход
// (blackhole), остальной трафик идёт как обычно.
func TestXrayCustom(t *testing.T) {
	xrayBin := os.Getenv(xraypanel.EnvXrayBin)
	if xrayBin == "" {
		t.Skipf("нужен %s", xraypanel.EnvXrayBin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer ok.Close()
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "denied") }))
	defer denied.Close()
	_, deniedPort, _ := net.SplitHostPort(denied.Listener.Addr().String())

	in, err := inbound.NewHysteria2(store.NewID(), "node", "HY", freeUDPPort(t), "127.0.0.1", false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	custom := `{"outbounds": [{"tag": "deny", "protocol": "blackhole"}],
	  "routing": {"rules": [{"type": "field", "port": "` + deniedPort + `", "outboundTag": "deny"}]}}`
	apiAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))
	cfg, err := inbound.Build(inbound.Options{APIAddr: apiAddr, Custom: custom}, []inbound.Inbound{in})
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
	uuid := store.NewUUID()
	if err := api.AddUser(ctx, in.Tag(), in.UserProtocol(), store.NewID(), uuid); err != nil {
		t.Fatal(err)
	}
	link, _ := in.Link(uuid, "HY")
	socks := startHysteriaClient(t, ctx, xrayBin, link)
	c := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: socks})},
		Timeout:   5 * time.Second,
	}
	resp, err := c.Get(ok.URL)
	if err != nil {
		t.Fatalf("обычный сайт: %v\n%s", err, proc.Logs())
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "ok" {
		t.Fatalf("обычный сайт: %q", b)
	}
	if resp, err := c.Get(denied.URL); err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) == "denied" {
			t.Fatal("правило администратора не сработало")
		}
	}
}
