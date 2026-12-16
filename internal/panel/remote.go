package panel

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
)

// Agent — агент сервера глазами панели (node.Client; интерфейс для тестов).
type Agent interface {
	Push(ctx context.Context, st *node.State) (*node.PushResult, error)
	Traffic(ctx context.Context, ack string) (*node.TrafficResponse, error)
	Status(ctx context.Context) (*node.Status, error)
	System(ctx context.Context) (*node.System, error)
	Logs(ctx context.Context) ([]string, error)
}

// NodeState — что панель знает о сервере с агентом по последнему обмену.
type NodeState struct {
	Online   bool      `json:"online"`
	LastSeen time.Time `json:"last_seen,omitzero"`
	// Error — агент недоступен или отказал.
	Error string `json:"error,omitempty"`
	// ApplyError — агент не применил конфиг Xray (работает прежний).
	ApplyError string       `json:"apply_error,omitempty"`
	SyncError  string       `json:"sync_error,omitempty"`
	Agent      *node.Status `json:"agent,omitempty"`
}

// Remotes — агенты серверов, кроме этого: панель присылает им состояние
// и забирает трафик. Методы безопасны для nil (одна панель без агентов).
type Remotes struct {
	Store *store.Store
	// Cert — сертификат панели для mTLS (LoadIdentity).
	Cert tls.Certificate
	Log  *slog.Logger
	// Dial — клиент к агенту; nil — node.NewClient по адресу и ключу.
	Dial func(n store.Node) (Agent, error)

	mu     sync.Mutex
	conns  map[string]conn
	states map[string]NodeState
	locks  map[string]*sync.Mutex
}

type conn struct {
	key   string
	agent Agent
}

func (r *Remotes) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// SettingPanelKey — seed ключа панели для mTLS с агентами (hex).
const SettingPanelKey = "agent_panel_key"

// LoadIdentity — сертификат панели для агентов и его отпечаток (он
// входит в ключ подключения каждого агента). Ключ создаётся при первом
// вызове и хранится в базе: с PostgreSQL его видят все копии панели.
func LoadIdentity(ctx context.Context, st *store.Store) (tls.Certificate, node.Pin, error) {
	v, err := st.Setting(ctx, SettingPanelKey)
	if err != nil {
		return tls.Certificate{}, node.Pin{}, err
	}
	seed, err := hex.DecodeString(v)
	if err != nil || len(seed) != ed25519.SeedSize {
		k, err := node.NewKey(node.Pin{})
		if err != nil {
			return tls.Certificate{}, node.Pin{}, err
		}
		seed = k.Seed[:]
		if err := st.SetSetting(ctx, SettingPanelKey, hex.EncodeToString(seed)); err != nil {
			return tls.Certificate{}, node.Pin{}, err
		}
	}
	priv := ed25519.NewKeyFromSeed(seed)
	cert, err := node.Certificate(priv, "eva-panel")
	if err != nil {
		return tls.Certificate{}, node.Pin{}, err
	}
	return cert, node.PinOf(priv.Public().(ed25519.PublicKey)), nil
}

// AgentKey — ключ подключения сервера n для команды установки агента.
func AgentKey(n store.Node, panel node.Pin) (node.Key, error) {
	var k node.Key
	seed, err := hex.DecodeString(n.AgentKey)
	if err != nil || len(seed) != len(k.Seed) {
		return k, errors.New("у сервера нет ключа агента")
	}
	copy(k.Seed[:], seed)
	k.PanelPin = panel
	return k, nil
}

func (r *Remotes) dial(n store.Node) (Agent, error) {
	if r.Dial != nil {
		return r.Dial(n)
	}
	k, err := AgentKey(n, node.Pin{})
	if err != nil {
		return nil, err
	}
	port := n.AgentPort
	if port == 0 {
		port = node.DefaultPort
	}
	return node.NewClient(n.Address, port, k.AgentPin(), r.Cert), nil
}

// agent — клиент к серверу n: один на сервер, пока не сменились адрес,
// порт или ключ.
func (r *Remotes) agent(n store.Node) (Agent, error) {
	key := fmt.Sprintf("%s|%d|%s", n.Address, n.AgentPort, n.AgentKey)
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.conns[n.ID]; ok && c.key == key {
		return c.agent, nil
	}
	a, err := r.dial(n)
	if err != nil {
		return nil, err
	}
	if c, ok := r.conns[n.ID]; ok {
		if cl, ok := c.agent.(*node.Client); ok {
			cl.Close()
		}
	}
	if r.conns == nil {
		r.conns = map[string]conn{}
	}
	r.conns[n.ID] = conn{key: key, agent: a}
	return a, nil
}

// lock — по очереди на сервер: состояние, собранное раньше, не должно
// прийти к агенту после более нового.
func (r *Remotes) lock(id string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}
	if r.locks[id] == nil {
		r.locks[id] = &sync.Mutex{}
	}
	return r.locks[id]
}

func (r *Remotes) setState(id string, f func(*NodeState)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = map[string]NodeState{}
	}
	s := r.states[id]
	f(&s)
	r.states[id] = s
}

// State — последнее известное состояние сервера.
func (r *Remotes) State(id string) NodeState {
	if r == nil {
		return NodeState{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.states[id]
}

func (r *Remotes) nodes(ctx context.Context) ([]store.Node, error) {
	all, err := r.Store.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, n := range all {
		if !n.IsLocal {
			out = append(out, n)
		}
	}
	return out, nil
}

// Any — есть ли серверы с агентами.
func (r *Remotes) Any(ctx context.Context) bool {
	if r == nil {
		return false
	}
	ns, err := r.nodes(ctx)
	return err == nil && len(ns) > 0
}

// Agent — клиент к агенту сервера id.
func (r *Remotes) Agent(ctx context.Context, id string) (Agent, error) {
	if r == nil {
		return nil, errors.New("серверы с агентами недоступны")
	}
	n, err := r.Store.NodeByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if n.IsLocal {
		return nil, errors.New("у сервера панели нет агента")
	}
	return r.agent(*n)
}

// PushAll присылает состояние всем серверам параллельно. Ошибки — с
// именами серверов; недоступный сервер не задерживает остальные.
func (r *Remotes) PushAll(ctx context.Context) error {
	if r == nil {
		return nil
	}
	ns, err := r.nodes(ctx)
	if err != nil {
		return err
	}
	errs := make([]error, len(ns))
	var wg sync.WaitGroup
	for i, n := range ns {
		wg.Go(func() {
			if err := r.Push(ctx, n); err != nil {
				errs[i] = fmt.Errorf("сервер %s: %w", n.Name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Push присылает серверу n его состояние из базы. Ошибка — агент
// недоступен или не применил конфиг; пользователи при неприменённом
// конфиге всё равно сверены с работающим ядром.
func (r *Remotes) Push(ctx context.Context, n store.Node) error {
	mu := r.lock(n.ID)
	mu.Lock()
	defer mu.Unlock()
	a, err := r.agent(n)
	if err != nil {
		r.setState(n.ID, func(s *NodeState) { s.Online, s.Error = false, err.Error() })
		return err
	}
	st, err := BuildState(ctx, r.Store, n.ID)
	if err != nil {
		return err
	}
	res, err := a.Push(ctx, st)
	if err != nil {
		r.setState(n.ID, func(s *NodeState) { s.Online, s.Error = false, err.Error() })
		return err
	}
	r.setState(n.ID, func(s *NodeState) {
		*s = NodeState{Online: true, LastSeen: time.Now(), ApplyError: res.ApplyError, SyncError: res.SyncError, Agent: &res.Status}
	})
	switch {
	case res.ApplyError != "":
		return errors.New(res.ApplyError)
	case res.SyncError != "":
		return errors.New(res.SyncError)
	}
	return nil
}

// CollectAll забирает трафик со всех серверов (параллельно) и записывает
// каждую порцию вместе с её подтверждением. Сбор с одного сервера идёт
// по очереди: два одновременных запроса с одним подтверждением получили
// бы одну порцию дважды.
func (r *Remotes) CollectAll(ctx context.Context, now time.Time) error {
	if r == nil {
		return nil
	}
	ns, err := r.nodes(ctx)
	if err != nil {
		return err
	}
	day := now.UTC().Format("2006-01-02")
	errs := make([]error, len(ns))
	var wg sync.WaitGroup
	for i, n := range ns {
		wg.Go(func() {
			if err := r.collect(ctx, n.ID, day); err != nil {
				r.setState(n.ID, func(s *NodeState) { s.Online, s.Error = false, err.Error() })
				errs[i] = fmt.Errorf("трафик сервера %s: %w", n.Name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (r *Remotes) collect(ctx context.Context, id, day string) error {
	mu := r.lock("traffic:" + id)
	mu.Lock()
	defer mu.Unlock()
	n, err := r.Store.NodeByID(ctx, id) // подтверждение — свежее, из базы
	if err != nil {
		return err
	}
	a, err := r.agent(*n)
	if err != nil {
		return err
	}
	t, err := a.Traffic(ctx, n.TrafficAck)
	if err != nil {
		return err
	}
	if t.Batch == "" {
		return nil
	}
	return r.Store.AddTraffic(ctx, n.ID, t.Batch, day, t.Traffic)
}

// BuildState — состояние сервера nodeID для его агента: включённые и
// выключенные инбаунды, активные пользователи, интерфейсы и пиры. Закрытые
// ключи клиентов AmneziaWG на сервер не уходят — только открытые.
func BuildState(ctx context.Context, st *store.Store, nodeID string) (*node.State, error) {
	s := &node.State{NodeID: nodeID, Users: map[string][]node.User{}, Peers: map[string][]awg.Peer{}, PeerUsers: map[string]map[string]string{}}
	var err error
	if s.Inbounds, err = st.Inbounds(ctx, nodeID); err != nil {
		return nil, err
	}
	if s.XrayCustom, err = st.XrayCustom(ctx); err != nil {
		return nil, err
	}
	for _, in := range s.Inbounds {
		if !in.Enabled {
			continue
		}
		users, err := st.ActiveUsersForInbound(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		list := make([]node.User, 0, len(users))
		for _, u := range users {
			list = append(list, node.User{ID: u.ID, UUID: u.UUID})
		}
		s.Users[in.ID] = list
	}
	if s.AWG, err = st.AWGInterfaces(ctx, nodeID); err != nil {
		return nil, err
	}
	for _, in := range s.AWG {
		peers, err := st.ActiveAWGPeers(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		for i, p := range peers {
			pub, err := p.PublicKey()
			if err != nil {
				return nil, err
			}
			peers[i].PublicKeyB64, peers[i].PrivateKey = pub, ""
		}
		s.Peers[in.ID] = peers
		if s.PeerUsers[in.ID], err = st.AWGPeerUsers(ctx, in.ID); err != nil {
			return nil, err
		}
	}
	return s, nil
}
