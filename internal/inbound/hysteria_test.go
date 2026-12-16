package inbound

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"

	vpnparser "github.com/lyovkindanil/Eva_Manager/internal/testutil/vpn4eva/profile"
)

func newTestHysteria(t *testing.T, obfs bool) Inbound {
	t.Helper()
	in, err := NewHysteria2("hy1", "node1", "HY-1", 443, "vpn.example.com", false, obfs, "")
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestNewHysteria2(t *testing.T) {
	in := newTestHysteria(t, true)
	if in.Network() != "udp" || in.Protocol != ProtocolHysteria2 {
		t.Fatalf("протокол: %+v", in)
	}
	block, _ := pem.Decode([]byte(in.Hysteria.Cert))
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyHostname("vpn.example.com"); err != nil {
		t.Errorf("сертификат не на адрес ссылки: %v", err)
	}
	if len(in.Hysteria.ObfsPassword) < 16 {
		t.Errorf("пароль salamander: %q", in.Hysteria.ObfsPassword)
	}
	ip, err := NewHysteria2("hy2", "node1", "HY-2", 443, "203.0.113.7", false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	block, _ = pem.Decode([]byte(ip.Hysteria.Cert))
	c, _ = x509.ParseCertificate(block.Bytes)
	if err := c.VerifyHostname("203.0.113.7"); err != nil {
		t.Errorf("сертификат не на IP: %v", err)
	}
	if ip.Hysteria.ObfsPassword != "" {
		t.Errorf("salamander без запроса")
	}
}

// Ссылка hysteria2:// разбирается парсером VPN4Eva и совпадает с моделью.
func TestHysteriaLinkParsedByVPN4Eva(t *testing.T) {
	for _, tc := range []struct {
		host string
		obfs bool
	}{{"vpn.example.com", true}, {"vpn.example.com", false}, {"203.0.113.7", false}, {"2001:db8::1", true}} {
		in, err := NewHysteria2("hy", "node", "HY", 8443, tc.host, false, tc.obfs, "")
		if err != nil {
			t.Fatal(err)
		}
		link, err := in.Link(testUUID, "Данил · HY")
		if err != nil {
			t.Fatal(err)
		}
		srv, err := vpnparser.ParseServer(link)
		if err != nil {
			t.Fatalf("%s: парсер VPN4Eva: %v", link, err)
		}
		h := srv.Hysteria2
		switch {
		case h == nil || srv.Protocol != vpnparser.ProtoHysteria2:
			t.Fatalf("%s: не hysteria2", link)
		case srv.Host != tc.host || srv.Port != 8443 || srv.Name != "Данил · HY":
			t.Errorf("%s: адрес %s:%d %q", link, srv.Host, srv.Port, srv.Name)
		case h.Password != testUUID || h.Insecure || len(h.Ports) != 0:
			t.Errorf("%s: %+v", link, h)
		}
		if tc.obfs != (h.Obfs == "salamander") || h.ObfsPassword != in.Hysteria.ObfsPassword {
			t.Errorf("%s: salamander %+v", link, h)
		}
		// sni — только у домена; у IP клиент берёт адрес сам.
		if want := tc.host; strings.Contains(want, ":") || want == "203.0.113.7" {
			if h.SNI != "" {
				t.Errorf("%s: sni у IP", link)
			}
		} else if h.SNI != want {
			t.Errorf("%s: sni %q", link, h.SNI)
		}
		u, _ := url.Parse(link)
		block, _ := pem.Decode([]byte(in.Hysteria.Cert))
		sum := sha256.Sum256(block.Bytes)
		if u.Query().Get("pinSHA256") != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: pinSHA256 не от сертификата", link)
		}
	}
}

func TestHysteriaFragment(t *testing.T) {
	in := newTestHysteria(t, true)
	in.Hysteria.Masquerade = "https://www.bing.com/"
	frag, err := in.ConfigFragment(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(frag)
	var f struct {
		Protocol string
		Port     int
		Settings struct {
			Version int
			Clients []any
		}
		StreamSettings struct {
			Network     string
			Security    string
			TLSSettings struct {
				ALPN         []string
				Certificates []struct{ Certificate, Key []string }
			}
			HysteriaSettings struct {
				Version    int
				Masquerade struct{ Type, URL string }
			}
			FinalMask struct {
				UDP []struct {
					Type     string
					Settings struct{ Password string }
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	ss := f.StreamSettings
	switch {
	case f.Protocol != "hysteria" || f.Settings.Version != 2 || len(f.Settings.Clients) != 0:
		t.Errorf("settings: %s", raw)
	case ss.Network != "hysteria" || ss.Security != "tls" || ss.HysteriaSettings.Version != 2:
		t.Errorf("stream: %s", raw)
	case len(ss.TLSSettings.Certificates) != 1 || strings.Join(ss.TLSSettings.Certificates[0].Certificate, "\n")+"\n" != in.Hysteria.Cert:
		t.Errorf("сертификат: %s", raw)
	case len(ss.FinalMask.UDP) != 1 || ss.FinalMask.UDP[0].Type != "salamander" || ss.FinalMask.UDP[0].Settings.Password != in.Hysteria.ObfsPassword:
		t.Errorf("salamander: %s", raw)
	case ss.HysteriaSettings.Masquerade.Type != "proxy" || ss.HysteriaSettings.Masquerade.URL != "https://www.bing.com/":
		t.Errorf("маскировка: %s", raw)
	}
}

func TestHysteriaValidate(t *testing.T) {
	good := newTestHysteria(t, false)
	for name, mut := range map[string]func(*Inbound){
		"нет настроек":        func(in *Inbound) { in.Hysteria = nil },
		"битый сертификат":    func(in *Inbound) { in.Hysteria.Cert = "x" },
		"чужой ключ":          func(in *Inbound) { _, k, _ := NewSelfSignedCert("a"); in.Hysteria.Key = k },
		"короткий salamander": func(in *Inbound) { in.Hysteria.ObfsPassword = "123" },
		"маскировка не URL":   func(in *Inbound) { in.Hysteria.Masquerade = "bing.com" },
	} {
		in := good
		h := *good.Hysteria
		in.Hysteria = &h
		mut(&in)
		if err := in.Validate(); err == nil {
			t.Errorf("%s: принято", name)
		}
	}
}
