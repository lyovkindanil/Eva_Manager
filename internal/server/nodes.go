package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/acme"
	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	"github.com/lyovkindanil/Eva_Manager/internal/sysnet"
)

// InstallScriptURL — install.sh из основной ветки репозитория.
const InstallScriptURL = "https://raw.githubusercontent.com/lyovkindanil/Eva_Manager/main/install.sh"

// AgentImage — Docker-образ панели и агента (публикуется с выпусками).
const AgentImage = "ghcr.io/lyovkindanil/eva-manager:latest"

func (s *Server) nodeRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/nodes", s.listNodes)
	api.HandleFunc("POST /api/nodes", s.createNode)
	api.HandleFunc("PATCH /api/nodes/{id}", s.patchNode)
	api.HandleFunc("DELETE /api/nodes/{id}", s.deleteNode)
	api.HandleFunc("GET /api/nodes/{id}/install", s.nodeInstall)
	api.HandleFunc("POST /api/nodes/{id}/rekey", s.rekeyNode)
	api.HandleFunc("POST /api/nodes/{id}/sync", s.syncNode)
	api.HandleFunc("GET /api/nodes/{id}/logs", s.nodeLogs)
}

// NodeView — сервер с его состоянием. У локального — состояние ядер
// панели, у остальных — что сообщил агент при последнем обмене.
type NodeView struct {
	store.Node
	// Online — агент ответил при последнем обмене (у локального — всегда).
	Online   bool      `json:"online"`
	LastSeen time.Time `json:"last_seen,omitzero"`
	Error    string    `json:"error,omitempty"`
	// ApplyError — сервер не принял конфиг Xray и работает с прежним.
	ApplyError string `json:"apply_error,omitempty"`
	SyncError  string `json:"sync_error,omitempty"`
	// AgentVersion — версия агента; пусто у локального.
	AgentVersion string       `json:"agent_version,omitempty"`
	Xray         *XrayStatus  `json:"xray,omitempty"`
	AWG          []awg.Status `json:"awg"`
	// Certs — сертификаты Let's Encrypt инбаундов сервера.
	Certs    []acme.Status `json:"certs"`
	Inbounds int           `json:"inbounds"`
	AWGCount int           `json:"awg_count"`
}

// Install — как поставить агента на сервер.
type Install struct {
	Key    string `json:"key"`
	Port   int    `json:"port"`
	Script string `json:"script"`
	Docker string `json:"docker"`
}

func (s *Server) nodeView(ctx context.Context, n store.Node) (NodeView, error) {
	v := NodeView{Node: n, AWG: []awg.Status{}, Certs: []acme.Status{}}
	inbs, err := s.Store.Inbounds(ctx, n.ID)
	if err != nil {
		return v, err
	}
	awgs, err := s.Store.AWGInterfaces(ctx, n.ID)
	if err != nil {
		return v, err
	}
	v.Inbounds, v.AWGCount = len(inbs), len(awgs)
	if n.IsLocal {
		v.Online = true
		x := s.xrayStatus(ctx)
		v.Xray = &x
		if s.AWG != nil {
			v.AWG = s.AWG()
		}
		if s.Certs != nil {
			v.Certs = s.Certs(ctx)
		}
		return v, nil
	}
	if v.AgentPort == 0 {
		v.AgentPort = node.DefaultPort
	}
	st := s.Remotes.State(n.ID)
	v.Online, v.LastSeen, v.Error, v.ApplyError, v.SyncError = st.Online, st.LastSeen, st.Error, st.ApplyError, st.SyncError
	if st.Agent != nil {
		a := st.Agent
		v.AgentVersion = a.Version
		v.Xray = &XrayStatus{Installed: a.Xray.Installed, Version: a.Xray.Version, State: a.Xray.State, Problem: a.Xray.Problem, API: a.Xray.Running}
		if a.AWG != nil {
			v.AWG = a.AWG
		}
		if a.Certs != nil {
			v.Certs = a.Certs
		}
	}
	if !st.Online && st.Error == "" && st.LastSeen.IsZero() {
		v.Error = "агент ещё не подключался: поставьте его командой установки"
	}
	return v, nil
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	if _, err := s.node(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	nodes, err := s.Store.Nodes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	out := []NodeView{}
	for _, n := range nodes {
		v, err := s.nodeView(r.Context(), n)
		if err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

type nodeInput struct {
	Name      *string `json:"name"`
	Address   *string `json:"address"`
	AgentPort *int    `json:"agent_port"`
}

// Install — ключ и команды установки агента сервера n.
func (s *Server) Install(n store.Node) (Install, error) {
	k, err := panel.AgentKey(n, s.PanelPin)
	if err != nil {
		return Install{}, err
	}
	port := n.AgentPort
	if port == 0 {
		port = node.DefaultPort
	}
	key := k.String()
	portArg, portEnv := "", ""
	if port != node.DefaultPort {
		portArg = fmt.Sprintf(" --agent-port %d", port)
		portEnv = fmt.Sprintf(" -e EVA_AGENT_LISTEN=0.0.0.0:%d", port)
	}
	return Install{
		Key:    key,
		Port:   port,
		Script: fmt.Sprintf("curl -fsSL %s | sudo sh -s -- --agent %s%s", InstallScriptURL, key, portArg),
		Docker: fmt.Sprintf("docker run -d --name eva-agent --restart unless-stopped --network host --cap-add NET_ADMIN --device /dev/net/tun -v eva-agent:/var/lib/eva-manager -e EVA_AGENT_KEY=%s%s %s agent",
			key, portEnv, AgentImage),
	}, nil
}

func newAgentSeed() (string, error) {
	k, err := node.NewKey(node.Pin{})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(k.Seed[:]), nil
}

func validPort(p int) error {
	if p < 1 || p > 65535 {
		return fmt.Errorf("порт %d вне 1–65535", p)
	}
	return nil
}

// createNode — новый сервер: в ответе ключ и команды установки агента.
func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	var in nodeInput
	if !readJSON(w, r, &in) {
		return
	}
	if s.Remotes == nil {
		writeError(w, http.StatusServiceUnavailable, "серверы с агентами недоступны")
		return
	}
	n := store.Node{AgentPort: node.DefaultPort}
	if in.Name != nil {
		n.Name = strings.TrimSpace(*in.Name)
	}
	if in.Address != nil {
		n.Address = strings.TrimSpace(*in.Address)
	}
	if in.AgentPort != nil && *in.AgentPort != 0 {
		if err := validPort(*in.AgentPort); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		n.AgentPort = *in.AgentPort
	}
	seed, err := newAgentSeed()
	if err != nil {
		s.fail(w, err)
		return
	}
	n.AgentKey = seed
	if err := s.Store.CreateNode(r.Context(), &n); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.writeNodeInstall(w, r, n, http.StatusCreated)
}

func (s *Server) writeNodeInstall(w http.ResponseWriter, r *http.Request, n store.Node, code int) {
	v, err := s.nodeView(r.Context(), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	inst, err := s.Install(n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, code, struct {
		NodeView
		Install Install `json:"install"`
	}{v, inst})
}

func (s *Server) nodeOr404(w http.ResponseWriter, r *http.Request) *store.Node {
	n, err := s.Store.NodeByID(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "сервер не найден")
		return nil
	}
	if err != nil {
		s.fail(w, err)
		return nil
	}
	return n
}

func (s *Server) nodeInstall(w http.ResponseWriter, r *http.Request) {
	n := s.nodeOr404(w, r)
	if n == nil {
		return
	}
	if n.IsLocal {
		writeError(w, http.StatusBadRequest, "панель работает на этом сервере, агент не нужен")
		return
	}
	s.writeNodeInstall(w, r, *n, http.StatusOK)
}

// rekeyNode — новый ключ агента: прежний агент перестаёт приниматься
// (например, сервер передали другим людям или ключ утёк).
func (s *Server) rekeyNode(w http.ResponseWriter, r *http.Request) {
	n := s.nodeOr404(w, r)
	if n == nil {
		return
	}
	if n.IsLocal {
		writeError(w, http.StatusBadRequest, "у сервера панели нет агента")
		return
	}
	seed, err := newAgentSeed()
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.Store.SetNodeAgentKey(r.Context(), n.ID, seed); err != nil {
		s.fail(w, err)
		return
	}
	n.AgentKey, n.TrafficAck = seed, ""
	s.writeNodeInstall(w, r, *n, http.StatusOK)
}

func (s *Server) patchNode(w http.ResponseWriter, r *http.Request) {
	n := s.nodeOr404(w, r)
	if n == nil {
		return
	}
	var in nodeInput
	if !readJSON(w, r, &in) {
		return
	}
	name, addr, port := n.Name, n.Address, n.AgentPort
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if in.Address != nil {
		addr = strings.TrimSpace(*in.Address)
	}
	if in.AgentPort != nil && !n.IsLocal {
		port = *in.AgentPort
		if port == 0 {
			port = node.DefaultPort
		}
		if err := validPort(port); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if !n.IsLocal && addr == "" {
		writeError(w, http.StatusBadRequest, "нужен адрес сервера")
		return
	}
	if err := s.Store.UpdateNode(r.Context(), n.ID, name, addr, port); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	n, err := s.Store.NodeByID(r.Context(), n.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !n.IsLocal && s.Remotes != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		_ = s.Remotes.Push(ctx, *n)
		cancel()
	}
	v, err := s.nodeView(r.Context(), *n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	n := s.nodeOr404(w, r)
	if n == nil {
		return
	}
	if err := s.Store.DeleteNode(r.Context(), n.ID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// syncNode — отправить серверу состояние сейчас («Проверить связь»).
func (s *Server) syncNode(w http.ResponseWriter, r *http.Request) {
	n := s.nodeOr404(w, r)
	if n == nil {
		return
	}
	if n.IsLocal {
		s.syncNow(r.Context())
	} else if s.Remotes != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		_ = s.Remotes.Push(ctx, *n)
		cancel()
	}
	v, err := s.nodeView(r.Context(), *n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) nodeLogs(w http.ResponseWriter, r *http.Request) {
	n := s.nodeOr404(w, r)
	if n == nil {
		return
	}
	if n.IsLocal {
		s.xrayLogs(w, r)
		return
	}
	a, err := s.Remotes.Agent(r.Context(), n.ID)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	lines, err := a.Logs(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"lines": lines})
}

// nodeForCreate — сервер для нового подключения: node_id из запроса или
// сервер панели.
func (s *Server) nodeForCreate(ctx context.Context, id string) (*store.Node, error) {
	if id == "" {
		return s.node(ctx)
	}
	return s.Store.NodeByID(ctx, id)
}

// system — что занято на сервере n: свой — из системы, у агента —
// спросить его. Агент недоступен — проверки нет (порт проверится при
// применении конфига).
type system struct {
	tcpBusy func(int) bool
	udpBusy func(int) bool
	nets    []netip.Prefix
}

func (s *Server) systemOf(ctx context.Context, n *store.Node) system {
	if n.IsLocal {
		return system{tcpBusy: sysnet.TCPBusy, udpBusy: sysnet.UDPBusy, nets: sysnet.Networks()}
	}
	free := func(int) bool { return false }
	sys := system{tcpBusy: free, udpBusy: free}
	a, err := s.Remotes.Agent(ctx, n.ID)
	if err != nil {
		return sys
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := a.System(ctx)
	if err != nil {
		s.Log.Warn("занятые порты сервера", "node", n.Name, "err", err)
		return sys
	}
	sys.tcpBusy = func(p int) bool { return slices.Contains(got.TCP, p) }
	sys.udpBusy = func(p int) bool { return slices.Contains(got.UDP, p) }
	sys.nets = got.Nets
	return sys
}
