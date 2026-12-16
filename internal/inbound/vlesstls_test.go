package inbound

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"

	vpnparser "github.com/lyovkindanil/Eva_Manager/internal/testutil/vpn4eva/profile"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

func newTestVLESSTLS(t *testing.T, host, transport string, acme bool) Inbound {
	t.Helper()
	in, err := NewVLESSTLS("vt-"+transport, "node1", "VT-"+transport, 443, host, transport, acme)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestNewVLESSTLS(t *testing.T) {
	ws := newTestVLESSTLS(t, "vpn.example.com", TransportWS, false)
	if ws.Network() != "tcp" || !strings.HasPrefix(ws.TLS.Path, "/") || len(ws.TLS.Path) < 8 {
		t.Errorf("ws: %+v", ws.TLS)
	}
	if ws.UserProtocol() != "vless-noflow" {
		t.Errorf("ws: пользователи без flow, а не %q", ws.UserProtocol())
	}
	g := newTestVLESSTLS(t, "vpn.example.com", TransportGRPC, false)
	if g.TLS.ServiceName == "" || g.UserProtocol() != "vless-noflow" {
		t.Errorf("grpc: %+v", g.TLS)
	}
	tcp := newTestVLESSTLS(t, "203.0.113.7", "", false)
	if tcp.TLS.Transport != TransportTCP || tcp.UserProtocol() != ProtocolVLESS || tcp.TLS.Flow() != DefaultFlow {
		t.Errorf("tcp: %+v", tcp.TLS)
	}
	if _, err := NewVLESSTLS("x", "n", "X", 443, "vpn.example.com", "kcp", false); err == nil {
		t.Error("неизвестный транспорт принят")
	}
	// Let's Encrypt — только на домен.
	if _, err := NewVLESSTLS("x", "n", "X", 443, "203.0.113.7", TransportWS, true); err == nil {
		t.Error("ACME на IP принят")
	}
	le := newTestVLESSTLS(t, "vpn.example.com", TransportTCP, true)
	if le.TLS.Cert != "" || le.ACMEDomain() != "vpn.example.com" {
		t.Errorf("ACME: %+v", le.TLS)
	}
	if ws.ACMEDomain() != "" {
		t.Error("самоподписанному не нужен Let's Encrypt")
	}
}

// Ссылки vless:// с TLS разбирает парсер VPN4Eva, и TLS у них проверяемый:
// клиент запомнит самоподписанный сертификат при первом подключении.
func TestVLESSTLSLinkParsedByVPN4Eva(t *testing.T) {
	for _, tc := range []struct {
		host, transport string
		acme            bool
	}{
		{"vpn.example.com", TransportTCP, false},
		{"vpn.example.com", TransportWS, true},
		{"vpn.example.com", TransportGRPC, false},
		{"203.0.113.7", TransportWS, false},
		{"2001:db8::1", TransportGRPC, false},
	} {
		in := newTestVLESSTLS(t, tc.host, tc.transport, tc.acme)
		link, err := in.Link(testUUID, "Данил · VT")
		if err != nil {
			t.Fatal(err)
		}
		srv, err := vpnparser.ParseServer(link)
		if err != nil {
			t.Fatalf("%s: парсер VPN4Eva: %v", link, err)
		}
		v := srv.VLESS
		switch {
		case v == nil:
			t.Fatalf("%s: не vless", link)
		case srv.Host != tc.host || srv.Port != 443 || srv.Name != "Данил · VT":
			t.Errorf("%s: адрес %s:%d %q", link, srv.Host, srv.Port, srv.Name)
		case v.UUID != testUUID || v.Security != "tls" || v.Insecure || v.Network != tc.transport:
			t.Errorf("%s: %+v", link, v)
		case v.Encryption != "" || v.Fingerprint != DefaultFingerprint:
			t.Errorf("%s: encryption/fp %+v", link, v)
		}
		if !srv.CheckedTLS() {
			t.Errorf("%s: VPN4Eva не будет проверять сертификат", link)
		}
		domain := !strings.Contains(tc.host, ":") && tc.host != "203.0.113.7"
		if domain != (v.SNI == tc.host) || (!domain && v.SNI != "") {
			t.Errorf("%s: sni %q", link, v.SNI)
		}
		switch tc.transport {
		case TransportTCP:
			if v.Flow != DefaultFlow || strings.Join(v.ALPN, ",") != "h2,http/1.1" {
				t.Errorf("%s: tcp %+v", link, v)
			}
		case TransportWS:
			if v.Path != in.TLS.Path || v.Flow != "" || strings.Join(v.ALPN, ",") != "http/1.1" {
				t.Errorf("%s: ws %+v", link, v)
			}
			if domain && v.Host != tc.host {
				t.Errorf("%s: ws host %q", link, v.Host)
			}
		case TransportGRPC:
			if v.ServiceName != in.TLS.ServiceName || v.Flow != "" || strings.Join(v.ALPN, ",") != "h2" {
				t.Errorf("%s: grpc %+v", link, v)
			}
		}
		u, _ := url.Parse(link)
		if u.Query().Has("insecure") || u.Query().Has("allowInsecure") {
			t.Errorf("%s: insecure в ссылке", link)
		}
	}
}

func TestVLESSTLSFragment(t *testing.T) {
	in := newTestVLESSTLS(t, "vpn.example.com", TransportWS, false)
	frag, err := in.ConfigFragment(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(frag)
	var f struct {
		Protocol string
		Settings struct {
			Decryption string
			Clients    []any
		}
		StreamSettings struct {
			Network     string
			Security    string
			TLSSettings struct {
				ALPN         []string
				Certificates []struct{ Certificate, Key []string }
			}
			WSSettings struct{ Path string }
		}
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	ss := f.StreamSettings
	switch {
	case f.Protocol != "vless" || f.Settings.Decryption != "none" || len(f.Settings.Clients) != 0:
		t.Errorf("settings: %s", raw)
	case ss.Network != "ws" || ss.Security != "tls" || ss.WSSettings.Path != in.TLS.Path:
		t.Errorf("stream: %s", raw)
	case strings.Join(ss.TLSSettings.ALPN, ",") != "http/1.1":
		t.Errorf("alpn: %v", ss.TLSSettings.ALPN)
	case len(ss.TLSSettings.Certificates) != 1 || strings.Join(ss.TLSSettings.Certificates[0].Certificate, "\n")+"\n" != in.TLS.Cert:
		t.Errorf("сертификат не тот: %s", raw)
	}
}

type fakeCerts map[string][2]string

func (f fakeCerts) Cert(domain string) (string, string, bool) {
	c, ok := f[domain]
	return c[0], c[1], ok
}

// Инбаунд с Let's Encrypt без выпущенного сертификата в конфиг не
// попадает, с выпущенным — идёт с ним.
func TestBuildSkipsACMEWithoutCert(t *testing.T) {
	le := newTestVLESSTLS(t, "vpn.example.com", TransportGRPC, true)
	hy, err := NewHysteria2("hy", "node1", "HY", 443, "vpn.example.com", true, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hy.Link(testUUID, "x"); err != nil {
		t.Fatal(err)
	}
	link, _ := hy.Link(testUUID, "x")
	if strings.Contains(link, "pinSHA256") || !strings.Contains(link, "sni=vpn.example.com") {
		t.Errorf("ссылка Hysteria2 с Let's Encrypt: %s", link)
	}
	count := func(certs CertSource) int {
		cfg, err := Build(Options{APIAddr: "127.0.0.1:10085", Certs: certs}, []Inbound{le, hy})
		if err != nil {
			t.Fatal(err)
		}
		var parsed struct{ Inbounds []struct{ Tag string } }
		json.Unmarshal(cfg, &parsed)
		return len(parsed.Inbounds)
	}
	if n := count(nil); n != 0 {
		t.Errorf("без сертификата в конфиге %d инбаундов", n)
	}
	cert, key, _ := NewSelfSignedCert("vpn.example.com")
	if n := count(fakeCerts{"vpn.example.com": {cert, key}}); n != 2 {
		t.Errorf("с сертификатом в конфиге %d инбаундов", n)
	}
}

// Все три транспорта VLESS TLS принимает настоящий Xray.
func TestVLESSTLSAcceptedByXray(t *testing.T) {
	bin := os.Getenv(xray.EnvXrayBin)
	if bin == "" {
		t.Skipf("не задан %s", xray.EnvXrayBin)
	}
	var list []Inbound
	for i, tr := range []string{TransportTCP, TransportWS, TransportGRPC} {
		in := newTestVLESSTLS(t, "vpn.example.com", tr, false)
		in.Port = 20443 + i
		list = append(list, in)
	}
	cfg, err := BuildConfig("127.0.0.1:10085", list)
	if err != nil {
		t.Fatal(err)
	}
	if err := xray.Test(context.Background(), bin, cfg); err != nil {
		t.Fatalf("Xray отверг конфиг: %v\n%s", err, cfg)
	}
}
