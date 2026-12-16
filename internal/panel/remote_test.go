package panel

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/db"
	"github.com/lyovkindanil/Eva_Manager/internal/db/dbtest"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// fakeAgent — агент в памяти: хранит последнее состояние и отдаёт трафик
// по тем же правилам подтверждения, что настоящий.
type fakeAgent struct {
	mu      sync.Mutex
	down    bool
	state   *node.State
	pushes  int
	pending map[string]xray.Traffic
	batch   string
	n       int
	// lose — потерять следующий ответ трафика (панель его не получит).
	lose bool
}

func (f *fakeAgent) Push(_ context.Context, st *node.State) (*node.PushResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("агент не отвечает")
	}
	f.state, f.pushes = st, f.pushes+1
	return &node.PushResult{Status: node.Status{Version: "test"}}, nil
}

func (f *fakeAgent) add(id string, b int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending == nil {
		f.pending = map[string]xray.Traffic{}
	}
	t := f.pending[id]
	t.Downlink += b
	f.pending[id] = t
}

func (f *fakeAgent) Traffic(_ context.Context, ack string) (*node.TrafficResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("агент не отвечает")
	}
	if f.batch != "" && ack == f.batch {
		f.pending, f.batch = nil, ""
	}
	res := &node.TrafficResponse{}
	if len(f.pending) > 0 {
		f.n++
		f.batch = "b" + string(rune('0'+f.n))
		res.Batch, res.Traffic = f.batch, map[string]xray.Traffic{}
		for k, v := range f.pending {
			res.Traffic[k] = v
		}
	}
	if f.lose {
		f.lose = false
		return nil, errors.New("ответ потерян")
	}
	return res, nil
}

func (f *fakeAgent) Status(context.Context) (*node.Status, error) { return &node.Status{}, nil }
func (f *fakeAgent) System(context.Context) (*node.System, error) { return &node.System{}, nil }
func (f *fakeAgent) Logs(context.Context) ([]string, error)       { return nil, nil }

// Состояние сервера уходит его агенту (без чужих подключений и без
// закрытых ключей клиентов), трафик агента учитывается ровно один раз,
// а недоступный сервер не мешает остальным.
func TestRemotes(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		s, local, localIn, api, p := setup(t, d)
		nl := store.Node{Name: "NL", Address: "nl.example.com", AgentPort: 7443}
		de := store.Node{Name: "DE", Address: "de.example.com", AgentPort: 7443}
		for _, n := range []*store.Node{&nl, &de} {
			if err := s.CreateNode(ctx, n); err != nil {
				t.Fatal(err)
			}
		}
		agents := map[string]*fakeAgent{nl.ID: {}, de.ID: {down: true}}
		p.Remotes = &Remotes{Store: s, Dial: func(n store.Node) (Agent, error) { return agents[n.ID], nil }}

		nlIn, err := inbound.NewVLESSReality(store.NewID(), nl.ID, "NL-1", 443, nl.Address, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CreateInbound(ctx, nlIn); err != nil {
			t.Fatal(err)
		}
		a, err := awg.New(store.NewID(), nl.ID, "NL-AWG", "awg0", 51820, nl.Address)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CreateAWG(ctx, a); err != nil {
			t.Fatal(err)
		}
		danil, err := s.CreateUser(ctx, "", "danil", "", 3000, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		boris, err := s.CreateUser(ctx, "", "boris", "", 0, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetUserDisabled(ctx, boris.ID, true); err != nil {
			t.Fatal(err)
		}

		// Сверка: локальное ядро и NL; DE недоступен — ошибка с именем.
		err = p.SyncUsers(ctx)
		if err == nil || !strings.Contains(err.Error(), "сервер DE") || strings.Contains(err.Error(), "NL") {
			t.Fatalf("ошибка сверки: %v", err)
		}
		if got := api.inCore(localIn.Tag()); len(got) != 1 || got[0] != danil.ID {
			t.Errorf("локальное ядро: %v", got)
		}
		st := agents[nl.ID].state
		if st == nil || st.NodeID != nl.ID || len(st.Inbounds) != 1 || st.Inbounds[0].ID != nlIn.ID {
			t.Fatalf("состояние NL: %+v", st)
		}
		if us := st.Users[nlIn.ID]; len(us) != 1 || us[0].ID != danil.ID || us[0].UUID != danil.UUID {
			t.Errorf("пользователи NL: %+v", us)
		}
		peers := st.Peers[a.ID]
		if len(peers) != 1 || peers[0].UserID != danil.ID || peers[0].PrivateKey != "" || peers[0].PublicKeyB64 == "" {
			t.Errorf("пиры NL: %+v", peers)
		}
		if len(st.PeerUsers[a.ID]) != 2 {
			t.Errorf("пиры для счётчиков: %v", st.PeerUsers[a.ID])
		}
		if ns := p.Remotes.State(nl.ID); !ns.Online || ns.Agent == nil || ns.Agent.Version != "test" {
			t.Errorf("NL: %+v", ns)
		}
		if ns := p.Remotes.State(de.ID); ns.Online || ns.Error == "" {
			t.Errorf("DE: %+v", ns)
		}

		// Трафик: ответ потерян — порция приходит снова вместе с новой и
		// учитывается один раз; локальный трафик тоже.
		ag := agents[nl.ID]
		ag.add(danil.ID, 1000)
		ag.lose = true
		if err := p.CollectOnce(ctx); err == nil {
			t.Error("потерянный ответ без ошибки")
		}
		ag.add(danil.ID, 500)
		api.traffic[danil.ID] = xray.Traffic{Uplink: 100}
		if err := p.CollectOnce(ctx); err != nil && !strings.Contains(err.Error(), "DE") {
			t.Fatal(err)
		}
		if err := p.CollectOnce(ctx); err != nil && !strings.Contains(err.Error(), "DE") {
			t.Fatal(err)
		}
		u, _ := s.UserByID(ctx, danil.ID)
		if u.TrafficUsed != 1600 {
			t.Fatalf("трафик danil: %d, ожидалось 1600", u.TrafficUsed)
		}
		nn, _ := s.NodeByID(ctx, nl.ID)
		ln, _ := s.NodeByID(ctx, local.ID)
		if nn.TrafficUsed != 1500 || ln.TrafficUsed != 100 {
			t.Errorf("трафик серверов: NL %d, локальный %d", nn.TrafficUsed, ln.TrafficUsed)
		}

		// Лимит исчерпан трафиком на NL — пользователь убран со всех
		// серверов.
		ag.add(danil.ID, 2000)
		if err := p.CollectOnce(ctx); err != nil && !strings.Contains(err.Error(), "DE") {
			t.Fatal(err)
		}
		u, _ = s.UserByID(ctx, danil.ID)
		if u.Status != store.UserLimited {
			t.Fatalf("статус: %s", u.Status)
		}
		if got := api.inCore(localIn.Tag()); len(got) != 0 {
			t.Errorf("локальное ядро после лимита: %v", got)
		}
		if us := ag.state.Users[nlIn.ID]; len(us) != 0 || len(ag.state.Peers[a.ID]) != 0 {
			t.Errorf("NL после лимита: %+v %+v", us, ag.state.Peers[a.ID])
		}
	})
}
