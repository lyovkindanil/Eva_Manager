package inbound

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// ConfigFragment — инбаунд в формате конфига Xray. Пользователи
// добавляются в работающее ядро через gRPC API (HandlerService),
// поэтому список clients в конфиге пуст.
//
// Инбаунд с сертификатом Let's Encrypt берёт его из certs; пока
// сертификата нет — ErrNoCert (Build такой инбаунд пропускает).
func (in Inbound) ConfigFragment(certs CertSource) (map[string]any, error) {
	if err := in.Validate(); err != nil {
		return nil, fmt.Errorf("инбаунд %q: %w", in.Name, err)
	}
	if c := in.Certs(); c != nil {
		cert, key, ok := c.resolve(in.LinkHost, certs)
		if !ok {
			return nil, ErrNoCert
		}
		if in.Protocol == ProtocolHysteria2 {
			return in.hysteriaFragment(cert, key), nil
		}
		return in.vlessTLSFragment(cert, key), nil
	}
	r := in.Reality
	return map[string]any{
		"tag":      in.Tag(),
		"listen":   "0.0.0.0",
		"port":     in.Port,
		"protocol": "vless",
		"settings": map[string]any{
			"clients":    []any{},
			"decryption": in.decryptionString(),
		},
		"streamSettings": map[string]any{
			"network":  "tcp",
			"security": "reality",
			"realitySettings": map[string]any{
				"show":        false,
				"dest":        r.Dest,
				"serverNames": r.ServerNames,
				"privateKey":  r.PrivateKey,
				"shortIds":    r.ShortIDs,
			},
		},
		"sniffing": map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
			"routeOnly":    true,
		},
	}, nil
}

// ErrNoCert — сертификат Let's Encrypt инбаунда ещё не выпущен.
var ErrNoCert = errors.New("сертификат Let's Encrypt ещё не выпущен")

// BuildConfig — полный конфиг Xray: базовый (gRPC API, статистика, выход,
// блокировка частных сетей) плюс включённые инбаунды.
func BuildConfig(apiAddr string, inbounds []Inbound) ([]byte, error) {
	return Build(Options{APIAddr: apiAddr}, inbounds)
}

// Options — всё, кроме инбаундов, из чего собирается конфиг узла.
type Options struct {
	// APIAddr — адрес gRPC API Xray (127.0.0.1:порт).
	APIAddr string
	// Custom — дополнительный конфиг администратора (ParseCustom); пусто —
	// без него.
	Custom string
	// Certs — сертификаты Let's Encrypt сервера; инбаунд, которому его
	// сертификат ещё не выпустили, в конфиг не попадает: VPN4Eva иначе
	// запомнил бы временный самоподписанный.
	Certs CertSource
}

// Build — BuildConfig с дополнительными настройками узла.
func Build(o Options, inbounds []Inbound) ([]byte, error) {
	custom, err := ParseCustom(o.Custom)
	if err != nil {
		return nil, fmt.Errorf("дополнительный конфиг: %w", err)
	}
	base, err := xray.BaseConfig(o.APIAddr)
	if err != nil {
		return nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(base, &cfg); err != nil {
		return nil, fmt.Errorf("базовый конфиг: %w", err)
	}
	list, _ := cfg["inbounds"].([]any)
	for _, in := range inbounds {
		if !in.Enabled {
			continue
		}
		frag, err := in.ConfigFragment(o.Certs)
		if errors.Is(err, ErrNoCert) {
			continue
		}
		if err != nil {
			return nil, err
		}
		list = append(list, frag)
	}
	cfg["inbounds"] = list
	if custom != nil {
		mergeCustom(cfg, custom)
	}
	return json.MarshalIndent(cfg, "", "  ")
}
