package inbound

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ProtocolVLESSTLS — VLESS поверх обычного TLS: tcp с Vision, WebSocket
// или gRPC. В отличие от Reality, нужен свой сертификат — самоподписанный
// (VPN4Eva запоминает его при первом подключении) или Let's Encrypt на
// домен; WebSocket и gRPC к тому же можно поставить за CDN или nginx.
const ProtocolVLESSTLS = "vless-tls"

// Транспорты VLESS TLS.
const (
	TransportTCP  = "tcp"
	TransportWS   = "ws"
	TransportGRPC = "grpc"
)

// VLESSTLS — настройки инбаунда VLESS TLS.
type VLESSTLS struct {
	CertPair
	// Transport — tcp (с flow Vision), ws или grpc.
	Transport string `json:"transport"`
	// Path — путь WebSocket (начинается с /).
	Path string `json:"path,omitempty"`
	// ServiceName — имя сервиса gRPC.
	ServiceName string `json:"service_name,omitempty"`
	// Fingerprint — uTLS-отпечаток клиента в ссылке.
	Fingerprint string `json:"fingerprint"`
}

// NewVLESSTLS — инбаунд VLESS TLS: случайный путь WebSocket или имя
// сервиса gRPC (сканер без них получит ошибку), сертификат —
// самоподписанный на адрес ссылки или Let's Encrypt, если acme.
func NewVLESSTLS(id, nodeID, name string, port int, linkHost, transport string, acme bool) (Inbound, error) {
	cp, err := NewCertPair(linkHost, acme)
	if err != nil {
		return Inbound{}, err
	}
	v := &VLESSTLS{CertPair: cp, Transport: transport, Fingerprint: DefaultFingerprint}
	if transport == "" {
		v.Transport = TransportTCP
	}
	sid, err := NewShortID()
	if err != nil {
		return Inbound{}, err
	}
	switch v.Transport {
	case TransportWS:
		v.Path = "/" + sid
	case TransportGRPC:
		v.ServiceName = "eva" + sid
	}
	in := Inbound{
		ID:       id,
		NodeID:   nodeID,
		Name:     name,
		Protocol: ProtocolVLESSTLS,
		Port:     port,
		LinkHost: linkHost,
		Enabled:  true,
		TLS:      v,
	}
	return in, in.Validate()
}

var (
	wsPathRe      = regexp.MustCompile(`^/[A-Za-z0-9._~\-/]*$`)
	serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9._\-]+$`)
)

func (v VLESSTLS) validate() error {
	switch v.Transport {
	case TransportTCP:
	case TransportWS:
		if !wsPathRe.MatchString(v.Path) {
			return fmt.Errorf("путь WebSocket %q: нужен вид /path (латиница, цифры, . _ - ~ /)", v.Path)
		}
	case TransportGRPC:
		if !serviceNameRe.MatchString(v.ServiceName) {
			return fmt.Errorf("имя сервиса gRPC %q: латиница, цифры, . _ -", v.ServiceName)
		}
	default:
		return fmt.Errorf("транспорт %q не поддерживается (tcp, ws или grpc)", v.Transport)
	}
	if v.Fingerprint == "" {
		return fmt.Errorf("пустой отпечаток uTLS (fp)")
	}
	return nil
}

// Flow — flow пользователей: Vision только у tcp.
func (v VLESSTLS) Flow() string {
	if v.Transport == TransportTCP {
		return DefaultFlow
	}
	return ""
}

// alpn — ALPN сервера и ссылки: WebSocket Xray работает только по
// HTTP/1.1, gRPC — только по h2.
func (v VLESSTLS) alpn() []string {
	switch v.Transport {
	case TransportWS:
		return []string{"http/1.1"}
	case TransportGRPC:
		return []string{"h2"}
	}
	return []string{"h2", "http/1.1"}
}

// vlessTLSFragment — инбаунд vless с security tls и выбранным транспортом.
func (in Inbound) vlessTLSFragment(cert, key string) map[string]any {
	v := in.TLS
	stream := map[string]any{
		"network":     v.Transport,
		"security":    "tls",
		"tlsSettings": tlsSettings(cert, key, v.alpn()...),
	}
	switch v.Transport {
	case TransportWS:
		stream["wsSettings"] = map[string]any{"path": v.Path}
	case TransportGRPC:
		stream["grpcSettings"] = map[string]any{"serviceName": v.ServiceName}
	}
	return map[string]any{
		"tag":      in.Tag(),
		"listen":   "0.0.0.0",
		"port":     in.Port,
		"protocol": "vless",
		"settings": map[string]any{
			"clients":    []any{},
			"decryption": "none",
		},
		"streamSettings": stream,
		"sniffing": map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
			"routeOnly":    true,
		},
	}
}

// vlessTLSLink — vless:// с security=tls в формате Xray/v2rayN: sni —
// домен (у IP не нужен), alpn, path и host у ws, serviceName и mode=gun у
// grpc. insecure в ссылку не идёт: VPN4Eva запоминает самоподписанный
// сертификат при первом подключении, а с insecure не проверял бы его.
func (in Inbound) vlessTLSLink(uuid, name string) (string, error) {
	v := in.TLS
	q := url.Values{
		"type":       {v.Transport},
		"security":   {"tls"},
		"encryption": {"none"},
		"fp":         {v.Fingerprint},
		"alpn":       {strings.Join(v.alpn(), ",")},
	}
	domain := net.ParseIP(in.LinkHost) == nil
	if domain {
		q.Set("sni", in.LinkHost)
	}
	switch v.Transport {
	case TransportTCP:
		q.Set("flow", v.Flow())
	case TransportWS:
		q.Set("path", v.Path)
		if domain {
			q.Set("host", in.LinkHost)
		}
	case TransportGRPC:
		q.Set("serviceName", v.ServiceName)
		q.Set("mode", "gun")
	}
	u := &url.URL{
		Scheme:   "vless",
		User:     url.User(uuid),
		Host:     net.JoinHostPort(in.LinkHost, strconv.Itoa(in.Port)),
		RawQuery: q.Encode(),
		Fragment: name,
	}
	return u.String(), nil
}
