package acme_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/acme"
	"github.com/lyovkindanil/Eva_Manager/internal/acme/acmetest"
)

func newManager(t *testing.T, p *acmetest.Pebble) *acme.Manager {
	t.Helper()
	for _, kv := range p.Env() {
		var k, v string
		for i := range kv {
			if kv[i] == '=' {
				k, v = kv[:i], kv[i+1:]
				break
			}
		}
		t.Setenv(k, v)
	}
	m, err := acme.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Выпуск через Pebble с настоящей проверкой HTTP-01: сертификат цепочкой
// до корня центра, на домен, сохраняется и повторно не выпускается.
func TestObtainWithPebble(t *testing.T) {
	p := acmetest.Start(t)
	m := newManager(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const domain = "vpn.eva.test"
	if _, _, ok := m.Cert(domain); ok {
		t.Fatal("сертификат до выпуска")
	}
	if !m.Ensure(ctx, []string{domain, "VPN.eva.test"}) {
		t.Fatalf("не выпущен: %+v", m.Statuses([]string{domain}))
	}
	certPEM, keyPEM, ok := m.Cert(domain)
	if !ok {
		t.Fatal("нет сертификата после выпуска")
	}
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	inter := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		c, _ := x509.ParseCertificate(der)
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: domain, Roots: p.Roots, Intermediates: inter}); err != nil {
		t.Fatalf("цепочка не до корня Pebble: %v", err)
	}
	st := m.Statuses([]string{domain})
	if len(st) != 1 || st[0].NotAfter.IsZero() || st[0].Error != "" {
		t.Errorf("статус: %+v", st)
	}
	if m.Ensure(ctx, []string{domain}) {
		t.Error("повторный выпуск действующего сертификата")
	}
}

// Порт 80 занят — ошибка в статусе и пауза перед повтором.
func TestObtainPortBusy(t *testing.T) {
	p := acmetest.Start(t)
	m := newManager(t, p)
	busy, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p.HTTPPort))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(busy, http.NotFoundHandler()) }()
	defer busy.Close()
	ctx := context.Background()
	if m.Ensure(ctx, []string{"busy.eva.test"}) {
		t.Fatal("выпущен при занятом порте")
	}
	st := m.Statuses([]string{"busy.eva.test"})
	if st[0].Error == "" || st[0].Retry.Before(time.Now().Add(5*time.Minute)) {
		t.Fatalf("статус: %+v", st)
	}
	busy.Close()
	// Пока ждёт — не пытается.
	if m.Ensure(ctx, []string{"busy.eva.test"}) {
		t.Fatal("попытка во время паузы")
	}
	// После паузы — снова пытается.
	m.Now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	if !m.Ensure(ctx, []string{"busy.eva.test"}) {
		t.Fatalf("после паузы: %+v", m.Statuses([]string{"busy.eva.test"}))
	}
}
