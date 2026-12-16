package inbound

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"
)

// CertPair — сертификат TLS инбаунда (Hysteria2, VLESS TLS).
//
// Свой — самоподписанный, хранится в базе (Cert, Key): клиенты проверяют
// его по отпечатку. ACME — сертификат Let's Encrypt на домен адреса
// ссылки: его получает и продлевает сервер инбаунда (пакет acme), в базе
// он не хранится, а в конфиг попадает из CertSource.
type CertPair struct {
	Cert string `json:"cert,omitempty"`
	Key  string `json:"key,omitempty"`
	ACME bool   `json:"acme,omitempty"`
}

// CertSource — сертификаты Let's Encrypt сервера по доменам. ok=false —
// сертификата ещё нет (инбаунд в конфиг не попадает, пока его не выпустят).
type CertSource interface {
	Cert(domain string) (certPEM, keyPEM string, ok bool)
}

// NewCertPair — самоподписанный сертификат на host или, если acme, пустая
// пара с отметкой ACME.
func NewCertPair(host string, acme bool) (CertPair, error) {
	if acme {
		return CertPair{ACME: true}, nil
	}
	cert, key, err := NewSelfSignedCert(host)
	if err != nil {
		return CertPair{}, err
	}
	return CertPair{Cert: cert, Key: key}, nil
}

// validate — свой сертификат должен сходиться с ключом; для ACME адрес
// ссылки должен быть доменом (на IP Let's Encrypt не выдаёт).
func (c CertPair) validate(linkHost string) error {
	if c.ACME {
		if !IsDomain(linkHost) {
			return fmt.Errorf("Let's Encrypt: адрес ссылки %q должен быть доменом (не IP)", linkHost)
		}
		return nil
	}
	k, err := tls.X509KeyPair([]byte(c.Cert), []byte(c.Key))
	if err != nil {
		return fmt.Errorf("сертификат: %w", err)
	}
	if len(k.Certificate) == 0 {
		return fmt.Errorf("сертификат: пусто")
	}
	return nil
}

// IsDomain — host похож на доменное имя: не IP, есть точка, только
// буквы, цифры, дефисы и точки.
func IsDomain(host string) bool {
	if host == "" || net.ParseIP(host) != nil || !strings.Contains(host, ".") || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// resolve — сертификат и ключ для конфига: свои или из certs по домену.
// ok=false — сертификат Let's Encrypt ещё не выпущен.
func (c CertPair) resolve(domain string, certs CertSource) (cert, key string, ok bool) {
	if !c.ACME {
		return c.Cert, c.Key, true
	}
	if certs == nil {
		return "", "", false
	}
	return certs.Cert(domain)
}

// PinSHA256 — SHA-256 сертификата (DER) в hex: параметр pinSHA256 ссылки,
// как его понимают официальный клиент Hysteria и Xray.
func (c CertPair) PinSHA256() (string, error) {
	cert, err := c.parse()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:]), nil
}

// KeyPinSHA256 — SHA-256 открытого ключа сертификата (SPKI) в base64:
// так отпечаток показывает и запоминает VPN4Eva (certificate_public_key_sha256
// sing-box).
func (c CertPair) KeyPinSHA256() (string, error) {
	cert, err := c.parse()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return b64std.EncodeToString(sum[:]), nil
}

func (c CertPair) parse() (*x509.Certificate, error) {
	if c.ACME {
		return nil, fmt.Errorf("сертификат Let's Encrypt: отпечаток не нужен")
	}
	block, _ := pem.Decode([]byte(c.Cert))
	if block == nil {
		return nil, fmt.Errorf("сертификат: не PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("сертификат: %w", err)
	}
	return cert, nil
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

// tlsSettings — tlsSettings Xray с сертификатом прямо в конфиге.
func tlsSettings(cert, key string, alpn ...string) map[string]any {
	return map[string]any{
		"alpn": alpn,
		"certificates": []any{map[string]any{
			"certificate": pemLines(cert),
			"key":         pemLines(key),
		}},
	}
}
