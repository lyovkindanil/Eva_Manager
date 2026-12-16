package store

import (
	"context"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/db"
	"github.com/lyovkindanil/Eva_Manager/internal/db/dbtest"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// Серверы с агентами: доступ новых пользователей ко всем серверам, смена
// адреса переносится в ссылки, удаление — с подключениями.
func TestNodes(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		s := New(d)
		local, err := s.EnsureLocalNode(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []Node{{Name: "", Address: "1.2.3.4"}, {Name: "NL", Address: ""}, {Name: "NL", Address: "1.2.3.4:7443"}, {Name: "NL", Address: "a b"}} {
			if err := s.CreateNode(ctx, &bad); err == nil {
				t.Errorf("сервер %+v создан", bad)
			}
		}
		nl := Node{Name: "NL", Address: "nl.example.com", AgentPort: 7443, AgentKey: "seed"}
		if err := s.CreateNode(ctx, &nl); err != nil {
			t.Fatal(err)
		}
		v6 := Node{Name: "DE", Address: "2001:db8::1", AgentPort: 7443}
		if err := s.CreateNode(ctx, &v6); err != nil {
			t.Fatalf("IPv6: %v", err)
		}
		nodes, err := s.Nodes(ctx)
		byID := map[string]Node{}
		for _, n := range nodes {
			byID[n.ID] = n
		}
		if err != nil || len(nodes) != 3 || !nodes[0].IsLocal || byID[nl.ID].AgentKey != "seed" || byID[nl.ID].AgentPort != 7443 {
			t.Fatalf("серверы: %v %+v", err, nodes)
		}

		in1, _ := inbound.NewVLESSReality(NewID(), local.ID, "Local", 443, "local.example.com", "")
		in2, _ := inbound.NewVLESSReality(NewID(), nl.ID, "NL-1", 443, "nl.example.com", "")
		in3, _ := inbound.NewVLESSReality(NewID(), nl.ID, "NL-CDN", 8443, "cdn.example.com", "")
		for _, in := range []inbound.Inbound{in1, in2, in3} {
			if err := s.CreateInbound(ctx, in); err != nil {
				t.Fatal(err)
			}
		}
		a, err := awg.New(NewID(), nl.ID, "NL-AWG", "awg0", 51820, "nl.example.com")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CreateAWG(ctx, a); err != nil {
			t.Fatal(err)
		}
		// Пользователь без узла — на всех серверах.
		u, err := s.CreateUser(ctx, "", "danil", "", 0, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		ins, _ := s.UserInbounds(ctx, u.ID)
		awgs, _ := s.UserAWGs(ctx, u.ID)
		if len(ins) != 3 || len(awgs) != 1 {
			t.Fatalf("доступ: %d инбаундов, %d AmneziaWG", len(ins), len(awgs))
		}

		// Новый адрес — в ссылках, где был прежний; свой адрес (CDN) не трогается.
		if err := s.UpdateNode(ctx, nl.ID, "Нидерланды", "5.6.7.8", 7500); err != nil {
			t.Fatal(err)
		}
		got, _ := s.NodeByID(ctx, nl.ID)
		if got.Name != "Нидерланды" || got.Address != "5.6.7.8" || got.AgentPort != 7500 {
			t.Fatalf("после изменения: %+v", got)
		}
		hosts := map[string]string{}
		ins, _ = s.Inbounds(ctx, nl.ID)
		for _, in := range ins {
			hosts[in.Name] = in.LinkHost
		}
		ifs, _ := s.AWGInterfaces(ctx, nl.ID)
		if hosts["NL-1"] != "5.6.7.8" || hosts["NL-CDN"] != "cdn.example.com" || ifs[0].LinkHost != "5.6.7.8" {
			t.Fatalf("адреса ссылок: %v, AWG %s", hosts, ifs[0].LinkHost)
		}
		if err := s.UpdateNode(ctx, local.ID, "Москва", "", 0); err != nil {
			t.Fatalf("локальный без адреса: %v", err)
		}

		if err := s.DeleteNode(ctx, local.ID); err == nil {
			t.Error("локальный сервер удалён")
		}
		if err := s.DeleteNode(ctx, nl.ID); err != nil {
			t.Fatal(err)
		}
		ins, _ = s.UserInbounds(ctx, u.ID)
		awgs, _ = s.UserAWGs(ctx, u.ID)
		if len(ins) != 1 || len(awgs) != 0 {
			t.Fatalf("после удаления сервера: %d инбаундов, %d AmneziaWG", len(ins), len(awgs))
		}
	})
}

// Порция трафика агента учитывается один раз, даже если пришла снова.
func TestAddTrafficAck(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		s := New(d)
		if _, err := s.EnsureLocalNode(ctx); err != nil {
			t.Fatal(err)
		}
		n := Node{Name: "NL", Address: "1.2.3.4", AgentPort: 7443}
		if err := s.CreateNode(ctx, &n); err != nil {
			t.Fatal(err)
		}
		u, err := s.CreateUser(ctx, "", "danil", "", 0, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		batch := map[string]xray.Traffic{u.ID: {Uplink: 100, Downlink: 900}, "удалённый": {Uplink: 5}}
		for range 2 {
			if err := s.AddTraffic(ctx, n.ID, "b1", "2026-12-16", batch); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.AddTraffic(ctx, n.ID, "b2", "2026-12-16", map[string]xray.Traffic{u.ID: {Downlink: 1000}}); err != nil {
			t.Fatal(err)
		}
		got, _ := s.UserByID(ctx, u.ID)
		node, _ := s.NodeByID(ctx, n.ID)
		if got.TrafficUsed != 2000 || node.TrafficAck != "b2" || node.TrafficUsed != 2005 {
			t.Fatalf("трафик пользователя %d, сервера %d, порция %q", got.TrafficUsed, node.TrafficUsed, node.TrafficAck)
		}
		days, _ := s.UserTrafficDaily(ctx, u.ID, 30)
		var up, down int64
		for _, d := range days {
			up += d.Uplink
			down += d.Downlink
		}
		if up != 100 || down != 1900 {
			t.Fatalf("по дням: %+v", days)
		}
	})
}
