package node

import (
	"context"
	"net/netip"
	"sync"

	"github.com/lyovkindanil/Eva_Manager/internal/acme"
	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// State — всё, что агенту нужно знать о своём сервере: инбаунды с
// ключами, интерфейсы AmneziaWG и кто из пользователей сейчас активен.
// Панель присылает его целиком (PUT /v1/state) после каждого изменения и
// раз в 30 секунд; агент хранит последнее на диске, поэтому без панели
// сервер продолжает работать с теми же пользователями.
type State struct {
	NodeID   string            `json:"node_id"`
	Inbounds []inbound.Inbound `json:"inbounds"`
	// Users — активные пользователи по id инбаунда.
	Users map[string][]User `json:"users"`
	AWG   []awg.Interface   `json:"awg"`
	// Peers — пиры активных пользователей по id интерфейса.
	Peers map[string][]awg.Peer `json:"peers"`
	// PeerUsers — public_key → id пользователя всех пиров интерфейса: по
	// ним счётчики UAPI относятся к пользователям.
	PeerUsers map[string]map[string]string `json:"peer_users"`
	// XrayCustom — дополнительный конфиг Xray администратора (общий для
	// всех серверов).
	XrayCustom string `json:"xray_custom,omitempty"`
}

// User — пользователь в ядре: email в Xray — его id.
type User struct {
	ID   string `json:"id"`
	UUID string `json:"uuid"`
}

// Source — State как источник данных panel.Panel на агенте (те же
// методы, что у store.Store). Безопасен для параллельного чтения и Set.
type Source struct {
	mu sync.RWMutex
	st State
}

// Set заменяет состояние.
func (s *Source) Set(st State) {
	s.mu.Lock()
	s.st = st
	s.mu.Unlock()
}

// Get — текущее состояние.
func (s *Source) Get() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.st
}

func (s *Source) XrayCustom(context.Context) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.st.XrayCustom, nil
}

func (s *Source) Inbounds(context.Context, string) ([]inbound.Inbound, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]inbound.Inbound{}, s.st.Inbounds...), nil
}

func (s *Source) ActiveUsersForInbound(_ context.Context, id string) ([]store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []store.User{}
	for _, u := range s.st.Users[id] {
		out = append(out, store.User{ID: u.ID, UUID: u.UUID, Status: store.UserActive})
	}
	return out, nil
}

func (s *Source) AWGInterfaces(context.Context, string) ([]awg.Interface, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]awg.Interface{}, s.st.AWG...), nil
}

func (s *Source) ActiveAWGPeers(_ context.Context, id string) ([]awg.Peer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]awg.Peer{}, s.st.Peers[id]...), nil
}

func (s *Source) AWGPeerUsers(_ context.Context, id string) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]string{}
	for k, v := range s.st.PeerUsers[id] {
		out[k] = v
	}
	return out, nil
}

// PushResult — ответ агента на новое состояние.
type PushResult struct {
	// ApplyError — конфиг Xray не применён (отвергнут или откачен);
	// пользователи при этом сверены с работающим ядром.
	ApplyError string `json:"apply_error,omitempty"`
	// SyncError — не удалось сверить пользователей или пиры.
	SyncError string `json:"sync_error,omitempty"`
	Status    Status `json:"status"`
}

// Status — состояние агента и его ядер.
type Status struct {
	Version string `json:"version"`
	Xray    Xray   `json:"xray"`
	// AWG — процессы интерфейсов AmneziaWG.
	AWG []awg.Status `json:"awg"`
	// Certs — сертификаты Let's Encrypt инбаундов сервера.
	Certs []acme.Status `json:"certs,omitempty"`
}

// Xray — состояние Xray на сервере агента.
type Xray struct {
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
	xray.State
	Problem string `json:"problem,omitempty"`
}

// TrafficRequest — забрать трафик. Ack — Batch прошлого ответа, который
// панель уже записала: агент его забывает.
type TrafficRequest struct {
	Ack string `json:"ack"`
}

// TrafficResponse — трафик пользователей, накопленный с последнего
// подтверждённого ответа. Пока панель не подтвердила Batch, агент
// присылает его снова (вместе с новым трафиком, под новым Batch), поэтому
// потерянный ответ не теряет и не удваивает трафик.
type TrafficResponse struct {
	Batch   string                  `json:"batch"`
	Traffic map[string]xray.Traffic `json:"traffic"`
}

// System — что занято на сервере агента: для выбора портов и подсетей
// новых подключений.
type System struct {
	TCP  []int          `json:"tcp"`
	UDP  []int          `json:"udp"`
	Nets []netip.Prefix `json:"nets"`
}
