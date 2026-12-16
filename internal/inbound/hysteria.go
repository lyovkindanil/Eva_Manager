package inbound

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// b64std — кодировка отпечатка ключа у VPN4Eva и sing-box.
var b64std = base64.StdEncoding

// ProtocolHysteria2 — Hysteria2 (QUIC, UDP). Xray-core принимает его
// своим инбаундом "hysteria" с 26-й версии, поэтому отдельная служба не
// нужна: пользователи, статистика и агенты — те же, что у VLESS.
const ProtocolHysteria2 = "hysteria2"

// Hysteria2 — настройки инбаунда Hysteria2.
type Hysteria2 struct {
	// CertPair — сертификат сервера: самоподписанный (клиент проверяет
	// его по отпечатку: pinSHA256 в ссылке, а VPN4Eva запоминает ключ при
	// первом подключении) или Let's Encrypt на домен.
	CertPair
	// ObfsPassword — пароль маскировки salamander; пусто — без неё
	// (обычный QUIC, похожий на HTTP/3).
	ObfsPassword string `json:"obfs_password,omitempty"`
	// Masquerade — сайт, который увидит сканер без пароля (Xray проксирует
	// его по HTTP/3); пусто — ответ 404. С salamander не нужен.
	Masquerade string `json:"masquerade,omitempty"`
}

// NewHysteria2 — инбаунд Hysteria2: самоподписанный сертификат на адрес
// ссылки (или Let's Encrypt, если acme), по желанию — маскировка
// salamander со случайным паролем.
func NewHysteria2(id, nodeID, name string, port int, linkHost string, acme, obfs bool, masquerade string) (Inbound, error) {
	cp, err := NewCertPair(linkHost, acme)
	if err != nil {
		return Inbound{}, err
	}
	h := &Hysteria2{CertPair: cp, Masquerade: strings.TrimSpace(masquerade)}
	if obfs {
		if h.ObfsPassword, err = NewObfsPassword(); err != nil {
			return Inbound{}, err
		}
	}
	in := Inbound{
		ID:       id,
		NodeID:   nodeID,
		Name:     name,
		Protocol: ProtocolHysteria2,
		Port:     port,
		LinkHost: linkHost,
		Enabled:  true,
		Hysteria: h,
	}
	return in, in.Validate()
}

func (h Hysteria2) validate() error {
	if h.ObfsPassword != "" && len(h.ObfsPassword) < 8 {
		return fmt.Errorf("пароль salamander короче 8 знаков")
	}
	if m := h.Masquerade; m != "" {
		u, err := url.Parse(m)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return fmt.Errorf("сайт маскировки %q: нужен адрес вида https://example.com/", m)
		}
	}
	return nil
}

// NewObfsPassword — пароль salamander: 16 случайных байт в base64url
// (без символов, которые пришлось бы экранировать в ссылке).
func NewObfsPassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("пароль salamander: %w", err)
	}
	return b64.EncodeToString(b), nil
}

// hysteriaFragment — инбаунд "hysteria" Xray: TLS с сертификатом панели
// (ALPN h3 Xray ставит сам), версия 2, salamander через finalmask.
func (in Inbound) hysteriaFragment(cert, key string) map[string]any {
	h := in.Hysteria
	hs := map[string]any{"version": 2}
	if h.Masquerade != "" {
		hs["masquerade"] = map[string]any{"type": "proxy", "url": h.Masquerade, "rewriteHost": true}
	}
	stream := map[string]any{
		"network":          "hysteria",
		"security":         "tls",
		"tlsSettings":      tlsSettings(cert, key, "h3"),
		"hysteriaSettings": hs,
	}
	if h.ObfsPassword != "" {
		stream["finalmask"] = map[string]any{"udp": []any{map[string]any{
			"type":     "salamander",
			"settings": map[string]any{"password": h.ObfsPassword},
		}}}
	}
	return map[string]any{
		"tag":      in.Tag(),
		"listen":   "0.0.0.0",
		"port":     in.Port,
		"protocol": "hysteria",
		"settings": map[string]any{
			"version": 2,
			"clients": []any{},
		},
		"streamSettings": stream,
		"sniffing": map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
			"routeOnly":    true,
		},
	}
}

// pemLines — PEM построчно: так Xray принимает сертификат прямо в конфиге.
func pemLines(s string) []string {
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

// hysteriaLink — ссылка hysteria2:// (формат официального клиента):
// пароль — uuid пользователя, sni — домен (у IP не нужен), pinSHA256 —
// отпечаток самоподписанного сертификата. insecure=1 в ссылку не идёт:
// VPN4Eva с ним отключил бы проверку сертификата целиком, а без него
// запоминает ключ при первом подключении.
func (in Inbound) hysteriaLink(secret, name string) (string, error) {
	h := in.Hysteria
	q := url.Values{}
	if net.ParseIP(in.LinkHost) == nil {
		q.Set("sni", in.LinkHost)
	}
	if !h.ACME {
		pin, err := h.PinSHA256()
		if err != nil {
			return "", fmt.Errorf("инбаунд %q: %w", in.Name, err)
		}
		q.Set("pinSHA256", pin)
	}
	if h.ObfsPassword != "" {
		q.Set("obfs", "salamander")
		q.Set("obfs-password", h.ObfsPassword)
	}
	u := &url.URL{
		Scheme:   "hysteria2",
		User:     url.User(secret),
		Host:     net.JoinHostPort(in.LinkHost, strconv.Itoa(in.Port)),
		Path:     "/",
		RawQuery: q.Encode(),
		Fragment: name,
	}
	return u.String(), nil
}
