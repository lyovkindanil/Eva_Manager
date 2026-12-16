package awg

import (
	"strings"
	"testing"

	vpnparser "github.com/lyovkindanil/Eva_Manager/internal/testutil/vpn4eva/profile"
)

// Обычный WireGuard: без маскировки на сервере и у клиента, ссылка
// wireguard:// и .conf без ключей AmneziaWG (их не принимает официальное
// приложение WireGuard).
func TestPlainWireGuard(t *testing.T) {
	in, err := NewOnNode("i1", "local", Options{Host: "203.0.113.7", Plain: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Name != "WireGuard" || in.Protocol() != "wireguard" || in.Settings.Obf != (Obfuscation{}) || in.Settings.MTU != PlainMTU {
		t.Fatalf("%+v", in)
	}
	p := newTestPeer(t, in, "10.8.0.5")
	conf, err := in.ClientConf(p, "Даша · WG")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"Jc", "Jmin", "Jmax", "S1", "S2", "H1", "I1"} {
		if strings.Contains(conf, "\n"+k+" =") {
			t.Fatalf("в .conf обычного WireGuard %s:\n%s", k, conf)
		}
	}
	dev, err := in.DeviceUAPI([]Peer{p})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"jc=", "s1=", "h1="} {
		if strings.Contains(dev, k) {
			t.Fatalf("маскировка в UAPI сервера: %s", dev)
		}
	}
	link, err := in.ClientLink(p, "Даша · WG")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, "wireguard://") {
		t.Fatal(link)
	}
	serverPub, _ := PublicKey(in.Settings.PrivateKey)
	for name, raw := range map[string]string{"conf": conf, "wireguard://": link} {
		s, err := vpnparser.ParseServer(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		w := s.WireGuard
		if s.Protocol != vpnparser.ProtoWireGuard || w.Amnezia != nil || s.Host != "203.0.113.7" || s.Port != DefaultPort ||
			w.PrivateKey != p.PrivateKey || w.PublicKey != serverPub || w.PresharedKey != p.PresharedKey ||
			len(w.Address) != 1 || w.Address[0].String() != "10.8.0.5/32" || w.MTU != PlainMTU {
			t.Fatalf("%s: %+v %+v", name, s, w)
		}
		if name == "wireguard://" && s.Name != "Даша · WG" {
			t.Errorf("название %q", s.Name)
		}
	}
	// Маскировка у обычного WireGuard — ошибка модели.
	bad := in
	bad.Settings.Obf = NewObfuscation()
	if err := bad.Validate(); err == nil {
		t.Error("маскировка у обычного WireGuard принята")
	}
}
