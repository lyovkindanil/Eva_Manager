package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyovkindanil/Eva_Manager/internal/db"
	"github.com/lyovkindanil/Eva_Manager/internal/db/dbtest"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	vpnparser "github.com/lyovkindanil/Eva_Manager/internal/testutil/vpn4eva/profile"
)

// tokenJSON — запрос с токеном администратора и JSON-телом.
func tokenJSON(t *testing.T, method, url string, body, into any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if into != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(out, into); err != nil {
			t.Fatalf("%s %s: %v\n%s", method, url, err, out)
		}
	}
	if resp.StatusCode >= 300 {
		t.Logf("%s %s: %d %s", method, url, resp.StatusCode, out)
	}
	return resp.StatusCode
}

// Сервер добавляется с ключом для агента (в нём отпечаток этой панели),
// подключения на нём по умолчанию берут его адрес, подписка ведёт на него.
func TestNodesAPI(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		st := store.New(d)
		if _, err := st.EnsureLocalNode(ctx); err != nil {
			t.Fatal(err)
		}
		cert, pin, err := panel.LoadIdentity(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		// Ключ панели постоянный.
		if _, pin2, _ := panel.LoadIdentity(ctx, st); pin2 != pin {
			t.Fatal("ключ панели сменился")
		}
		s := &Server{DB: d, Store: st, Web: builtWeb, Token: testToken, Panel: &fakePanel{}, Xray: Xray{Problem: func() string { return "" }},
			Remotes: &panel.Remotes{Store: st, Cert: cert}, PanelPin: pin}
		ts := httptest.NewServer(s.Handler())
		t.Cleanup(ts.Close)

		if code := tokenJSON(t, "POST", ts.URL+"/api/nodes", map[string]any{"name": "NL", "address": "1.2.3.4:7443"}, nil); code != 400 {
			t.Fatalf("адрес с портом: %d", code)
		}
		var created struct {
			NodeView
			Install Install `json:"install"`
		}
		if code := tokenJSON(t, "POST", ts.URL+"/api/nodes", map[string]any{"name": "NL", "address": "nl.example.com"}, &created); code != 201 {
			t.Fatalf("создание сервера: %d", code)
		}
		k, err := node.ParseKey(created.Install.Key)
		if err != nil || k.PanelPin != pin {
			t.Fatalf("ключ агента: %v %+v", err, k)
		}
		if created.Install.Port != node.DefaultPort || !strings.Contains(created.Install.Script, "--agent "+created.Install.Key) ||
			!strings.Contains(created.Install.Docker, "EVA_AGENT_KEY="+created.Install.Key) || !strings.HasSuffix(created.Install.Docker, " agent") {
			t.Fatalf("команды установки: %+v", created.Install)
		}
		if created.Online || created.Error == "" {
			t.Errorf("агент ещё не ставился: %+v", created.NodeView)
		}

		// Ключ в списке не отдаётся.
		_, body := get(t, ts.URL+"/api/nodes")
		if strings.Contains(body, k.String()) || strings.Contains(body, "agent_key") {
			t.Fatalf("ключ агента в списке серверов: %s", body)
		}

		// Инбаунд на сервере NL без адреса — адрес сервера.
		var res struct {
			Item InboundView `json:"item"`
		}
		if code := tokenJSON(t, "POST", ts.URL+"/api/inbounds", map[string]any{"node_id": created.ID, "name": "NL-1", "port": 443}, &res); code != 201 {
			t.Fatalf("инбаунд на NL: %d", code)
		}
		if res.Item.NodeID != created.ID || res.Item.Host != "nl.example.com" {
			t.Fatalf("инбаунд: %+v", res.Item)
		}
		// Тот же порт на сервере панели — можно, на NL — нет.
		if code := tokenJSON(t, "POST", ts.URL+"/api/inbounds", map[string]any{"node_id": created.ID, "name": "NL-2", "port": 443}, nil); code != 409 {
			t.Fatalf("повтор порта на NL: %d", code)
		}
		if code := tokenJSON(t, "POST", ts.URL+"/api/inbounds", map[string]any{"node_id": "нет", "name": "X", "host": "x.example.com"}, nil); code != 400 {
			t.Fatalf("несуществующий сервер: %d", code)
		}

		// Пользователь — на всех серверах; ссылка в подписке ведёт на NL.
		var u UserView
		if code := tokenJSON(t, "POST", ts.URL+"/api/users", map[string]any{"name": "danil"}, &u); code != 201 {
			t.Fatalf("пользователь: %d", code)
		}
		if len(u.Access) != 1 {
			t.Fatalf("доступ: %+v", u.Access)
		}
		_, sub := get(t, ts.URL+"/sub/"+u.SubToken)
		raw, _ := base64.StdEncoding.DecodeString(sub)
		v, err := vpnparser.ParseVLESS(strings.TrimSpace(string(raw)))
		if err != nil || v.Server != "nl.example.com" || v.Port != 443 {
			t.Fatalf("ссылка в подписке: %v %+v", err, v)
		}

		// Новый адрес сервера — в ссылках.
		if code := tokenJSON(t, "PATCH", ts.URL+"/api/nodes/"+created.ID, map[string]any{"address": "5.6.7.8"}, nil); code != 200 {
			t.Fatalf("смена адреса: %d", code)
		}
		_, sub = get(t, ts.URL+"/sub/"+u.SubToken)
		raw, _ = base64.StdEncoding.DecodeString(sub)
		if !strings.Contains(string(raw), "@5.6.7.8:443") {
			t.Fatalf("подписка после смены адреса: %s", raw)
		}

		// Новый ключ — другой агент.
		var rekeyed struct {
			Install Install `json:"install"`
		}
		if code := tokenJSON(t, "POST", ts.URL+"/api/nodes/"+created.ID+"/rekey", nil, &rekeyed); code != 200 || rekeyed.Install.Key == created.Install.Key {
			t.Fatalf("новый ключ: %d", code)
		}

		// Сервер панели не удаляется; NL — вместе с подключениями.
		var nodes []NodeView
		tokenJSON(t, "GET", ts.URL+"/api/nodes", nil, &nodes)
		if len(nodes) != 2 || !nodes[0].IsLocal || !nodes[0].Online {
			t.Fatalf("серверы: %+v", nodes)
		}
		if code := tokenJSON(t, "DELETE", ts.URL+"/api/nodes/"+nodes[0].ID, nil, nil); code != 400 {
			t.Fatalf("удаление сервера панели: %d", code)
		}
		if code := tokenJSON(t, "DELETE", ts.URL+"/api/nodes/"+created.ID, nil, nil); code != 200 {
			t.Fatalf("удаление NL: %d", code)
		}
		var ins []InboundView
		tokenJSON(t, "GET", ts.URL+"/api/inbounds", nil, &ins)
		if len(ins) != 0 {
			t.Fatalf("инбаунды после удаления сервера: %+v", ins)
		}
	})
}
