package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Client — панель к агенту одного сервера.
type Client struct {
	base string
	hc   *http.Client
}

// NewClient — клиент к агенту host:port с отпечатком ключа agent; panel —
// сертификат панели.
func NewClient(host string, port int, agent Pin, panel tls.Certificate) *Client {
	tr := &http.Transport{
		TLSClientConfig:     ClientTLS(panel, agent),
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     2 * time.Minute,
		ForceAttemptHTTP2:   true,
	}
	return &Client{
		base: "https://" + net.JoinHostPort(host, strconv.Itoa(port)),
		// Применение конфига на агенте ждёт перезапуска Xray (до ~15 с).
		hc: &http.Client{Transport: tr, Timeout: 90 * time.Second},
	}
}

// Close закрывает простаивающие соединения.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

// Push отправляет агенту состояние сервера.
func (c *Client) Push(ctx context.Context, st *State) (*PushResult, error) {
	var res PushResult
	return &res, c.do(ctx, http.MethodPut, "/v1/state", st, &res)
}

// Traffic забирает трафик, подтверждая прошлый ответ ack.
func (c *Client) Traffic(ctx context.Context, ack string) (*TrafficResponse, error) {
	var res TrafficResponse
	return &res, c.do(ctx, http.MethodPost, "/v1/traffic", TrafficRequest{Ack: ack}, &res)
}

// Status — состояние агента.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	var res Status
	return &res, c.do(ctx, http.MethodGet, "/v1/status", nil, &res)
}

// System — занятые на сервере порты и подсети.
func (c *Client) System(ctx context.Context) (*System, error) {
	var res System
	return &res, c.do(ctx, http.MethodGet, "/v1/system", nil, &res)
}

// Logs — последние строки журнала Xray на сервере.
func (c *Client) Logs(ctx context.Context) ([]string, error) {
	var res struct {
		Lines []string `json:"lines"`
	}
	return res.Lines, c.do(ctx, http.MethodGet, "/v1/xray/logs", nil, &res)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return explain(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("агент ответил %s", resp.Status)
	}
	return json.Unmarshal(data, out)
}

// explain — ошибки соединения понятными словами.
func explain(err error) error {
	s := err.Error()
	switch {
	case strings.Contains(s, "ключ не совпадает"):
		return errors.New("на сервере другой агент: ключ не совпадает с выданным панелью (переустановите агента с новым ключом)")
	case strings.Contains(s, "connection refused"):
		return errors.New("агент не отвечает: соединение отклонено (служба не запущена или порт закрыт)")
	case strings.Contains(s, "certificate required"), strings.Contains(s, "bad certificate"):
		return errors.New("агент не принял панель: он установлен с ключом другой панели")
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(s, "i/o timeout"), strings.Contains(s, "Client.Timeout"):
		return errors.New("агент не отвечает: превышено время ожидания (проверьте адрес и что порт открыт в файрволе)")
	}
	return err
}
