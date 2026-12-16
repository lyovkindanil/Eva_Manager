package inbound

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// b64std — кодировка отпечатка ключа у VPN4Eva и sing-box.
var b64std = base64.StdEncoding

// ProtocolHysteria2 — Hysteria2 (QUIC, UDP). Xray-core принимает его
// своим инбаундом "hysteria" с 26-й версии, поэтому отдельная служба не
// нужна: пользователи, статистика и агенты — те же, что у VLESS.
const ProtocolHysteria2 = "hysteria2"

// Hysteria2 — настройки инбаунда Hysteria2.
type Hysteria2 struct {
	// Cert и Key — самоподписанный сертификат сервера (PEM). Клиент
	// проверяет его по отпечатку: pinSHA256 в ссылке, а VPN4Eva
	// запоминает ключ при первом подключении.
	Cert string `json:"cert"`
	Key  string `json:"key"`
	// ObfsPassword — пароль маскировки salamander; пусто — без неё
	// (обычный QUIC, похожий на HTTP/3).
	ObfsPassword string `json:"obfs_password,omitempty"`
	// Masquerade — сайт, который увидит сканер без пароля (Xray проксирует
	// его по HTTP/3); пусто — ответ 404. С salamander не нужен.
	Masquerade string `json:"masquerade,omitempty"`
}

// NewHysteria2 — инбаунд Hysteria2: самоподписанный сертификат на адрес
// ссылки, по желанию — маскировка salamander со случайным паролем.
func NewHysteria2(id, nodeID, name string, port int, linkHost string, obfs bool, masquerade string) (Inbound, error) {
	cert, key, err := NewSelfSignedCert(linkHost)
	if err != nil {
		return Inbound{}, err
	}
	h := &Hysteria2{Cert: cert, Key: key, Masquerade: strings.TrimSpace(masquerade)}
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
	c, err := tls.X509KeyPair([]byte(h.Cert), []byte(h.Key))
	if err != nil {
		return fmt.Errorf("сертификат: %w", err)
	}
	if len(c.Certificate) == 0 {
		return fmt.Errorf("сертификат: пусто")
	}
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

// PinSHA256 — SHA-256 сертификата (DER) в hex: параметр pinSHA256 ссылки,
// как его понимают официальный клиент Hysteria и Xray.
func (h Hysteria2) PinSHA256() (string, error) {
	block, _ := pem.Decode([]byte(h.Cert))
	if block == nil {
		return "", fmt.Errorf("сертификат: не PEM")
	}
	sum := sha256.Sum256(block.Bytes)
	return hex.EncodeToString(sum[:]), nil
}

// KeyPinSHA256 — SHA-256 открытого ключа сертификата (SPKI) в base64:
// так отпечаток показывает и запоминает VPN4Eva (certificate_public_key_sha256
// sing-box).
func (h Hysteria2) KeyPinSHA256() (string, error) {
	block, _ := pem.Decode([]byte(h.Cert))
	if block == nil {
		return "", fmt.Errorf("сертификат: не PEM")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("сертификат: %w", err)
	}
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return b64std.EncodeToString(sum[:]), nil
}

// NewSelfSignedCert — сертификат ECDSA P-384 на host (IP или домен) на
// 10 лет: клиенты проверяют его по отпечатку, а не по сроку и центру.
func NewSelfSignedCert(host string) (certPEM, keyPEM string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("ключ сертификата: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return "", "", err
	}
	name := host
	if name == "" {
		name = "eva-manager"
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return "", "", fmt.Errorf("сертификат: %w", err)
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}))
	return certPEM, keyPEM, nil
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
func (in Inbound) hysteriaFragment() map[string]any {
	h := in.Hysteria
	hs := map[string]any{"version": 2}
	if h.Masquerade != "" {
		hs["masquerade"] = map[string]any{"type": "proxy", "url": h.Masquerade, "rewriteHost": true}
	}
	stream := map[string]any{
		"network":  "hysteria",
		"security": "tls",
		"tlsSettings": map[string]any{
			"alpn": []string{"h3"},
			"certificates": []any{map[string]any{
				"certificate": pemLines(h.Cert),
				"key":         pemLines(h.Key),
			}},
		},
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
	pin, err := h.PinSHA256()
	if err != nil {
		return "", fmt.Errorf("инбаунд %q: %w", in.Name, err)
	}
	q := url.Values{}
	if net.ParseIP(in.LinkHost) == nil {
		q.Set("sni", in.LinkHost)
	}
	q.Set("pinSHA256", pin)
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
