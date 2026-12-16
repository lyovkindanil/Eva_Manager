package inbound

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

const testCustom = `{
  "outbounds": [{"tag": "warp", "protocol": "freedom", "settings": {"domainStrategy": "UseIPv4"}}],
  "routing": {"rules": [{"type": "field", "domain": ["full:chatgpt.com"], "outboundTag": "warp"}], "domainStrategy": "IPIfNonMatch"},
  "dns": {"servers": ["1.1.1.1"]}
}`

func TestParseCustom(t *testing.T) {
	if m, err := ParseCustom("  "); m != nil || err != nil {
		t.Fatalf("пусто: %v %v", m, err)
	}
	if _, err := ParseCustom(testCustom); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"не JSON":             `{`,
		"массив":              `[]`,
		"инбаунды":            `{"inbounds": []}`,
		"неизвестный ключ":    `{"api": {}}`,
		"занятый тег":         `{"outbounds": [{"tag": "direct", "protocol": "freedom"}]}`,
		"тег инбаунда":        `{"outbounds": [{"tag": "in-1", "protocol": "freedom"}]}`,
		"дубль тега":          `{"outbounds": [{"tag": "a", "protocol": "freedom"}, {"tag": "a", "protocol": "blackhole"}]}`,
		"без тега":            `{"outbounds": [{"protocol": "freedom"}]}`,
		"без протокола":       `{"outbounds": [{"tag": "a"}]}`,
		"routing не объект":   `{"routing": []}`,
		"routing.неизвестное": `{"routing": {"foo": 1}}`,
		"хвост":               `{} {}`,
	} {
		if _, err := ParseCustom(raw); err == nil {
			t.Errorf("%s: принято", name)
		}
	}
}

// Дополнение дописывается, а не заменяет: выходы панели первые (direct
// по умолчанию), правило панели о частных сетях — раньше правил
// администратора.
func TestBuildWithCustom(t *testing.T) {
	in := newTestInbound(t, false)
	cfg, err := Build(Options{APIAddr: "127.0.0.1:10085", Custom: testCustom}, []Inbound{in})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Outbounds []struct{ Tag string }
		Routing   struct {
			DomainStrategy string
			Rules          []struct {
				OutboundTag string
				IP          []string
			}
		}
		DNS      map[string]any
		Inbounds []any
	}
	if err := json.Unmarshal(cfg, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Outbounds) != 3 || c.Outbounds[0].Tag != "direct" || c.Outbounds[2].Tag != "warp" {
		t.Errorf("выходы: %+v", c.Outbounds)
	}
	if len(c.Routing.Rules) != 2 || c.Routing.Rules[0].OutboundTag != "block" || c.Routing.Rules[1].OutboundTag != "warp" || c.Routing.DomainStrategy != "IPIfNonMatch" {
		t.Errorf("правила: %+v", c.Routing)
	}
	if c.DNS == nil || len(c.Inbounds) != 1 {
		t.Errorf("dns/инбаунды: %s", cfg)
	}
	if bin := os.Getenv(xray.EnvXrayBin); bin != "" {
		if err := xray.Test(context.Background(), bin, cfg); err != nil {
			t.Fatalf("Xray отверг конфиг с дополнением: %v", err)
		}
	}
	if _, err := Build(Options{APIAddr: "127.0.0.1:10085", Custom: `{"inbounds": []}`}, nil); err == nil {
		t.Error("плохое дополнение принято")
	}
}

func TestRedactConfig(t *testing.T) {
	enc := newTestInbound(t, true)
	hy := newTestHysteria(t, true)
	hy.ID = "hy"
	cfg, err := BuildConfig("127.0.0.1:10085", []Inbound{enc, hy})
	if err != nil {
		t.Fatal(err)
	}
	out := string(RedactConfig(cfg))
	for _, secret := range []string{enc.Reality.PrivateKey, enc.Reality.Encryption.Seed, hy.Hysteria.ObfsPassword, "PRIVATE KEY"} {
		if strings.Contains(out, secret) {
			t.Errorf("в показанном конфиге секрет %.20s…", secret)
		}
	}
	if !strings.Contains(out, "BEGIN CERTIFICATE") {
		t.Error("сертификат (открытый) пропал")
	}
}
