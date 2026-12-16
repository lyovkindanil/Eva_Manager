// Package acme получает и продлевает сертификаты Let's Encrypt для
// инбаундов с TLS (VLESS TLS, Hysteria2) на домене.
//
// Сертификат выпускает тот сервер, где работает инбаунд (панель или
// агент): проверка HTTP-01 идёт на его порт 80, который поднимается
// только на время выпуска. Сертификаты лежат в каталоге данных
// (acme/<домен>.pem: ключ и цепочка), в конфиг Xray они попадают целиком
// (inbound.CertSource). Продление — за 30 дней до конца срока.
package acme

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
)

// Переменные окружения: другой центр сертификации (ACME directory),
// например тестовый Let's Encrypt staging или Pebble в тестах, и
// дополнительный корневой сертификат для его HTTPS.
const (
	EnvDirectory = "EVA_ACME_DIR"
	EnvCA        = "EVA_ACME_CA"
	EnvHTTP      = "EVA_ACME_HTTP"
)

// RenewBefore — за сколько до конца срока продлевать.
const RenewBefore = 30 * 24 * time.Hour

// Status — сертификат домена для панели.
type Status struct {
	Domain string `json:"domain"`
	// NotAfter — до какого числа действует выпущенный сертификат.
	NotAfter time.Time `json:"not_after,omitzero"`
	// Error — последняя ошибка выпуска или продления; Retry — когда
	// следующая попытка.
	Error string    `json:"error,omitempty"`
	Retry time.Time `json:"retry,omitzero"`
}

// Manager — сертификаты сервера. Нулевой Manager не годится: New.
type Manager struct {
	// Dir — каталог сертификатов и ключа учётной записи ACME.
	Dir string
	// DirectoryURL — ACME directory; по умолчанию Let's Encrypt.
	DirectoryURL string
	// HTTPAddr — где слушать проверку HTTP-01; по умолчанию ":80".
	HTTPAddr   string
	HTTPClient *http.Client
	Log        *slog.Logger
	// Now — часы (в тестах подменяются).
	Now func() time.Time

	mu    sync.Mutex // выпуск: по одному
	smu   sync.Mutex
	fails map[string]*failure
	kick  chan struct{}
}

type failure struct {
	err   string
	n     int
	retry time.Time
}

// New — менеджер с каталогом dir и настройками из окружения.
func New(dir string, log *slog.Logger) (*Manager, error) {
	m := &Manager{Dir: dir, DirectoryURL: os.Getenv(EnvDirectory), HTTPAddr: os.Getenv(EnvHTTP), Log: log}
	if ca := os.Getenv(EnvCA); ca != "" {
		pemData, err := os.ReadFile(ca)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvCA, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("%s: нет сертификатов PEM", EnvCA)
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{RootCAs: pool}
		m.HTTPClient = &http.Client{Transport: tr, Timeout: time.Minute}
	}
	return m, nil
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

func (m *Manager) path(domain string) string {
	return filepath.Join(m.Dir, strings.ToLower(domain)+".pem")
}

// Cert — выпущенный и ещё действующий сертификат домена (цепочка) и его
// ключ в PEM. Реализует inbound.CertSource.
func (m *Manager) Cert(domain string) (certPEM, keyPEM string, ok bool) {
	if m == nil {
		return "", "", false
	}
	certPEM, keyPEM, leaf, err := m.load(domain)
	if err != nil || !m.now().Before(leaf.NotAfter) {
		return "", "", false
	}
	return certPEM, keyPEM, true
}

func (m *Manager) load(domain string) (certPEM, keyPEM string, leaf *x509.Certificate, err error) {
	raw, err := os.ReadFile(m.path(domain))
	if err != nil {
		return "", "", nil, err
	}
	var certs, keys []byte
	for rest := raw; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type == "CERTIFICATE" {
			certs = append(certs, pem.EncodeToMemory(b)...)
		} else {
			keys = append(keys, pem.EncodeToMemory(b)...)
		}
	}
	pair, err := tls.X509KeyPair(certs, keys)
	if err != nil {
		return "", "", nil, fmt.Errorf("%s: %w", m.path(domain), err)
	}
	leaf, err = x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return "", "", nil, err
	}
	return string(certs), string(keys), leaf, nil
}

// Statuses — состояние сертификатов доменов.
func (m *Manager) Statuses(domains []string) []Status {
	out := []Status{}
	for _, d := range uniq(domains) {
		st := Status{Domain: d}
		if _, _, leaf, err := m.load(d); err == nil {
			st.NotAfter = leaf.NotAfter
		}
		m.smu.Lock()
		if f := m.fails[d]; f != nil {
			st.Error, st.Retry = f.err, f.retry
		}
		m.smu.Unlock()
		out = append(out, st)
	}
	return out
}

func uniq(domains []string) []string {
	out := []string{}
	for _, d := range domains {
		d = strings.ToLower(d)
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// Ensure выпускает недостающие и продлевает истекающие сертификаты
// доменов. После ошибки домен ждёт (10 минут, дальше дольше, до 6 часов):
// у Let's Encrypt лимит неудачных проверок. changed — появился новый
// сертификат (конфиг Xray надо пересобрать).
func (m *Manager) Ensure(ctx context.Context, domains []string) (changed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range uniq(domains) {
		if _, _, leaf, err := m.load(d); err == nil && m.now().Add(RenewBefore).Before(leaf.NotAfter) {
			continue
		}
		m.smu.Lock()
		f := m.fails[d]
		wait := f != nil && m.now().Before(f.retry)
		m.smu.Unlock()
		if wait {
			continue
		}
		m.log().Info("Let's Encrypt: выпускаю сертификат", "domain", d)
		err := m.obtain(ctx, d)
		m.smu.Lock()
		if err != nil {
			if f == nil {
				f = &failure{}
				if m.fails == nil {
					m.fails = map[string]*failure{}
				}
				m.fails[d] = f
			}
			f.n++
			f.err = err.Error()
			f.retry = m.now().Add(min(10*time.Minute<<(f.n-1), 6*time.Hour))
			m.log().Warn("Let's Encrypt: сертификат не выпущен", "domain", d, "err", err, "retry", f.retry)
		} else {
			delete(m.fails, d)
			changed = true
			m.log().Info("Let's Encrypt: сертификат выпущен", "domain", d)
		}
		m.smu.Unlock()
	}
	return changed
}

// Kick — проверить сертификаты сейчас, не дожидаясь минуты (Run), —
// например, после нового инбаунда. Пауза после ошибок соблюдается.
func (m *Manager) Kick() {
	if m == nil {
		return
	}
	select {
	case m.kickCh() <- struct{}{}:
	default:
	}
}

func (m *Manager) kickCh() chan struct{} {
	m.smu.Lock()
	defer m.smu.Unlock()
	if m.kick == nil {
		m.kick = make(chan struct{}, 1)
	}
	return m.kick
}

// Run — раз в минуту (и по Kick) Ensure для доменов из domains; если
// появился сертификат — changed (пересобрать и применить конфиг).
func (m *Manager) Run(ctx context.Context, domains func(context.Context) []string, changed func(context.Context)) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	kick := m.kickCh()
	for {
		if ds := domains(ctx); len(ds) > 0 && m.Ensure(ctx, ds) {
			changed(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

// obtain — выпуск по RFC 8555 с проверкой HTTP-01.
func (m *Manager) obtain(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	key, err := m.accountKey()
	if err != nil {
		return err
	}
	dir := m.DirectoryURL
	if dir == "" {
		dir = acme.LetsEncryptURL
	}
	c := &acme.Client{Key: key, DirectoryURL: dir, HTTPClient: m.HTTPClient, UserAgent: "eva-manager"}
	if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return fmt.Errorf("учётная запись ACME: %w", err)
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(domain))
	if err != nil {
		return fmt.Errorf("заказ: %w", err)
	}
	if order.Status != acme.StatusReady {
		if err := m.authorize(ctx, c, order); err != nil {
			return err
		}
		if _, err := c.WaitOrder(ctx, order.URI); err != nil {
			return fmt.Errorf("заказ: %w", err)
		}
	}
	certKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{domain}}, certKey)
	if err != nil {
		return err
	}
	der, _, err := c.CreateCertFromOrder(ctx, order, csr, true)
	if err != nil {
		return fmt.Errorf("выпуск: %w", err)
	}
	kder, err := x509.MarshalPKCS8PrivateKey(certKey)
	if err != nil {
		return err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder})
	for _, b := range der {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b})...)
	}
	return writeAtomic(m.path(domain), out)
}

// authorize — проверки HTTP-01 заказа: на время проверки слушает порт 80.
func (m *Manager) authorize(ctx context.Context, c *acme.Client, order *acme.Order) error {
	tokens := map[string]string{}
	var tmu sync.Mutex
	addr := m.HTTPAddr
	if addr == "" {
		addr = ":80"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("проверка HTTP-01 нужен свободный TCP-порт 80 (%s): %w", addr, err)
	}
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tmu.Lock()
			body, ok := tokens[r.URL.Path]
			tmu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	for _, u := range order.AuthzURLs {
		z, err := c.GetAuthorization(ctx, u)
		if err != nil {
			return fmt.Errorf("авторизация: %w", err)
		}
		if z.Status == acme.StatusValid {
			continue
		}
		var chal *acme.Challenge
		for _, ch := range z.Challenges {
			if ch.Type == "http-01" {
				chal = ch
			}
		}
		if chal == nil {
			return fmt.Errorf("центр не предлагает проверку http-01 для %s", z.Identifier.Value)
		}
		body, err := c.HTTP01ChallengeResponse(chal.Token)
		if err != nil {
			return err
		}
		tmu.Lock()
		tokens[c.HTTP01ChallengePath(chal.Token)] = body
		tmu.Unlock()
		if _, err := c.Accept(ctx, chal); err != nil {
			return fmt.Errorf("проверка: %w", err)
		}
		if _, err := c.WaitAuthorization(ctx, z.URI); err != nil {
			return fmt.Errorf("проверка домена %s (порт 80 должен быть доступен из интернета, а A-запись домена — указывать на этот сервер): %w", z.Identifier.Value, err)
		}
	}
	return nil
}

// accountKey — ключ учётной записи ACME (создаётся при первом выпуске).
func (m *Manager) accountKey() (crypto.Signer, error) {
	path := filepath.Join(m.Dir, "account.key")
	if raw, err := os.ReadFile(path); err == nil {
		b, _ := pem.Decode(raw)
		if b == nil {
			return nil, fmt.Errorf("%s: не PEM", path)
		}
		k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		s, ok := k.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("%s: не ключ подписи", path)
		}
		return s, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return nil, err
	}
	return k, nil
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
