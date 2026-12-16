package node

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestKeyRoundTrip(t *testing.T) {
	k, err := NewKey(Pin{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	s := k.String()
	if !strings.HasPrefix(s, KeyPrefix) || len(s) > 100 {
		t.Fatalf("ключ %q", s)
	}
	got, err := ParseKey("  " + s + "\n")
	if err != nil || got != k {
		t.Fatalf("ParseKey: %v %+v", err, got)
	}
	for _, bad := range []string{"", "eva1_", s[:len(s)-2], strings.TrimPrefix(s, KeyPrefix)} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q): ожидалась ошибка", bad)
		}
	}
}

// agentServer — агент с ключом k на httptest: отвечает 200 на /v1/status.
func agentServer(t *testing.T, k Key) (host string, port int) {
	t.Helper()
	cfg, err := ServerTLS(k)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"version":"test"}`))
	}))
	srv.TLS = cfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	h, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ = strconv.Atoi(p)
	return h, port
}

func panelCert(t *testing.T) (tls.Certificate, Pin) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	c, err := Certificate(priv, "panel")
	if err != nil {
		t.Fatal(err)
	}
	return c, PinOf(pub)
}

// Взаимная проверка ключей: агент принимает только свою панель, панель —
// только своего агента.
func TestMutualPinning(t *testing.T) {
	ctx := context.Background()
	cert, pin := panelCert(t)
	k, _ := NewKey(pin)
	host, port := agentServer(t, k)

	st, err := NewClient(host, port, k.AgentPin(), cert).Status(ctx)
	if err != nil || st.Version != "test" {
		t.Fatalf("своя панель: %v %+v", err, st)
	}

	// Чужая панель (ключ не тот, что в ключе агента).
	other, _ := panelCert(t)
	if _, err := NewClient(host, port, k.AgentPin(), other).Status(ctx); err == nil {
		t.Error("чужая панель принята агентом")
	} else {
		t.Log(err)
	}

	// Подменённый агент: панель ждёт другой ключ.
	k2, _ := NewKey(pin)
	_, err = NewClient(host, port, k2.AgentPin(), cert).Status(ctx)
	if err == nil || !strings.Contains(err.Error(), "другой агент") {
		t.Errorf("подменённый агент: %v", err)
	}
}

func TestSourceCopies(t *testing.T) {
	var s Source
	s.Set(State{Users: map[string][]User{"in": {{ID: "u", UUID: "x"}}}, PeerUsers: map[string]map[string]string{"i": {"k": "u"}}})
	ctx := context.Background()
	users, _ := s.ActiveUsersForInbound(ctx, "in")
	if len(users) != 1 || users[0].ID != "u" || users[0].UUID != "x" {
		t.Fatalf("users: %+v", users)
	}
	m, _ := s.AWGPeerUsers(ctx, "i")
	m["k"] = "changed"
	if again, _ := s.AWGPeerUsers(ctx, "i"); again["k"] != "u" {
		t.Error("AWGPeerUsers отдаёт внутреннюю карту")
	}
}
