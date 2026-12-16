// Package node — связь панели с агентами на других серверах (этап 4).
//
// Агент — тот же бинарник в режиме `eva-manager agent`: держит на своём
// сервере Xray и AmneziaWG по состоянию, которое присылает панель, и
// отдаёт ей трафик. Канал — HTTPS с взаимной проверкой (mTLS) по
// закреплённым ключам: панель знает публичный ключ агента, агент — ключ
// панели, удостоверяющих центров нет.
//
// Ключ подключения (Key) панель выдаёт при добавлении сервера: в нём
// закрытый ключ агента и отпечаток ключа панели. Поэтому подменить
// агента или панель нельзя и при первом соединении.
package node

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// KeyPrefix — начало ключа подключения: по нему ключ узнаётся в командах
// и не путается с токеном администратора.
const KeyPrefix = "eva1_"

// DefaultPort — порт агента по умолчанию (TCP).
const DefaultPort = 7443

// Key — ключ подключения агента: закрытый ключ агента (seed Ed25519) и
// отпечаток ключа панели, которой агент подчиняется.
type Key struct {
	Seed     [ed25519.SeedSize]byte
	PanelPin Pin
}

// Pin — SHA-256 открытого ключа (SubjectPublicKeyInfo) сертификата.
type Pin [sha256.Size]byte

func (p Pin) String() string { return hex.EncodeToString(p[:]) }

// ParsePin — отпечаток из hex.
func ParsePin(s string) (Pin, error) {
	var p Pin
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(p) {
		return p, errors.New("отпечаток ключа: ожидалось 64 hex-символа")
	}
	copy(p[:], b)
	return p, nil
}

// NewKey — новый ключ агента для панели с отпечатком panel.
func NewKey(panel Pin) (Key, error) {
	k := Key{PanelPin: panel}
	if _, err := rand.Read(k.Seed[:]); err != nil {
		return k, err
	}
	return k, nil
}

// String — ключ для команды установки: eva1_ + base64url(seed ‖ pin).
func (k Key) String() string {
	return KeyPrefix + base64.RawURLEncoding.EncodeToString(append(k.Seed[:], k.PanelPin[:]...))
}

// ParseKey — ключ из строки String.
func ParseKey(s string) (Key, error) {
	var k Key
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, KeyPrefix) {
		return k, fmt.Errorf("ключ подключения должен начинаться с %s", KeyPrefix)
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, KeyPrefix))
	if err != nil || len(b) != len(k.Seed)+len(k.PanelPin) {
		return k, errors.New("ключ подключения повреждён: скопируйте его из панели целиком")
	}
	copy(k.Seed[:], b)
	copy(k.PanelPin[:], b[len(k.Seed):])
	return k, nil
}

// AgentPin — отпечаток ключа агента: его панель закрепляет за сервером.
func (k Key) AgentPin() Pin {
	return PinOf(ed25519.NewKeyFromSeed(k.Seed[:]).Public().(ed25519.PublicKey))
}

// Certificate — самоподписанный сертификат агента из ключа.
func (k Key) Certificate() (tls.Certificate, error) {
	return Certificate(ed25519.NewKeyFromSeed(k.Seed[:]), "eva-agent")
}

// PinOf — отпечаток открытого ключа Ed25519.
func PinOf(pub ed25519.PublicKey) Pin {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		panic(err) // Ed25519 всегда сериализуется
	}
	return sha256.Sum256(der)
}

// Certificate — самоподписанный сертификат для ключа priv. Срок и имя
// ничего не значат: стороны сверяют только отпечаток ключа.
func Certificate(priv ed25519.PrivateKey, name string) (tls.Certificate, error) {
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

// verifyPin — проверка сертификата стороны по отпечатку ключа.
func verifyPin(want Pin) func([][]byte, [][]*x509.Certificate) error {
	return func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return errors.New("сертификат не предъявлен")
		}
		c, err := x509.ParseCertificate(raw[0])
		if err != nil {
			return err
		}
		pub, ok := c.PublicKey.(ed25519.PublicKey)
		if !ok {
			return errors.New("ключ сертификата не Ed25519")
		}
		if PinOf(pub) != want {
			return errors.New("ключ не совпадает с закреплённым")
		}
		return nil
	}
}

// ServerTLS — настройки TLS агента: свой сертификат из ключа, клиент
// обязан предъявить ключ панели.
func ServerTLS(k Key) (*tls.Config, error) {
	cert, err := k.Certificate()
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// Цепочку не проверяем (её нет), отпечаток — в VerifyPeerCertificate.
		ClientAuth:            tls.RequireAnyClientCert,
		VerifyPeerCertificate: verifyPin(k.PanelPin),
	}, nil
}

// ClientTLS — настройки TLS панели к агенту с отпечатком agent.
func ClientTLS(panel tls.Certificate, agent Pin) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{panel},
		// Удостоверяющих центров нет: вместо цепочки и имени сверяется
		// отпечаток ключа агента.
		InsecureSkipVerify:    true, //nolint:gosec // проверка — verifyPin
		VerifyPeerCertificate: verifyPin(agent),
	}
}
