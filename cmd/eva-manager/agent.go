package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/buildinfo"
	"github.com/lyovkindanil/Eva_Manager/internal/config"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/node"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/sysnet"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// Переменные окружения агента.
const (
	envAgentKey    = "EVA_AGENT_KEY"
	envAgentListen = "EVA_AGENT_LISTEN"
)

// Файлы агента в каталоге данных.
const (
	agentKeyFile     = "agent.key"
	agentStateFile   = "agent-state.json"
	agentTrafficFile = "agent-traffic.json"
)

// agentCmd — `eva-manager agent`: сервер под управлением панели на
// другой машине. Xray и AmneziaWG — те же, что у панели; базы нет,
// пользователей и подключения присылает панель (PUT /v1/state), трафик
// она забирает сама (POST /v1/traffic). Последнее состояние хранится на
// диске: без панели сервер продолжает работать.
func agentCmd(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string) error {
	keyArg := os.Getenv(envAgentKey)
	listen := os.Getenv(envAgentListen)
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--key" && i+1 < len(args):
			keyArg = args[i+1]
			i++
		case a == "--listen" && i+1 < len(args):
			listen = args[i+1]
			i++
		case strings.HasPrefix(a, node.KeyPrefix):
			keyArg = a
		default:
			return fmt.Errorf("agent: неизвестный параметр %s (eva-manager agent [--key eva1_…] [--listen 0.0.0.0:%d])", a, node.DefaultPort)
		}
	}
	if listen == "" {
		listen = fmt.Sprintf("0.0.0.0:%d", node.DefaultPort)
	}
	if _, _, err := net.SplitHostPort(listen); err != nil {
		return fmt.Errorf("%s: ожидался адрес вида 0.0.0.0:%d", envAgentListen, node.DefaultPort)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	key, err := agentKey(cfg.DataDir, keyArg)
	if err != nil {
		return err
	}
	tlsCfg, err := node.ServerTLS(key)
	if err != nil {
		return err
	}

	a := &agent{dir: cfg.DataDir, log: log, src: &node.Source{}}
	if err := a.load(); err != nil {
		return err
	}
	a.pn = &panel.Panel{Source: a.src, NodeID: a.src.Get().NodeID, Log: log}
	cs, err := startCores(ctx, cfg, log, a.pn, a.src.Get().Inbounds, a.collect)
	if err != nil {
		return err
	}
	defer cs.close()
	a.cores, a.apiAddr = cs, cfg.XrayAPI
	log.Info("eva-manager agent", "version", buildinfo.Version, "listen", listen, "key", key.AgentPin().String()[:16])

	// Сверка раз в Tick: после падения процессов пользователи и пиры
	// возвращаются, даже если панель недоступна.
	cs.core.wg.Add(1)
	go func() {
		defer cs.core.wg.Done()
		t := time.NewTicker(panel.Tick)
		defer t.Stop()
		for {
			if err := a.pn.SyncLocal(ctx); err != nil {
				log.Warn("сверка с ядром", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	hs := newHTTP(a.handler())
	hs.TLSConfig = tlsCfg
	// Чужие соединения без ключа панели — в журнал коротко.
	hs.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelDebug)
	errc := make(chan error, 1)
	go func() { errc <- hs.ServeTLS(ln, "", "") }()
	select {
	case err = <-errc:
	case <-ctx.Done():
	}
	log.Info("остановка агента")
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	_ = hs.Shutdown(sctx)
	cs.core.stop()
	if cs.core.proc == nil {
		a.collect(sctx) // трафик AmneziaWG до остановки интерфейсов
	}
	cs.close()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// agentKey — ключ из параметра (запоминается в файле) или из файла.
func agentKey(dir, arg string) (node.Key, error) {
	path := filepath.Join(dir, agentKeyFile)
	if arg != "" {
		k, err := node.ParseKey(arg)
		if err != nil {
			return k, err
		}
		if err := writeFileAtomic(path, []byte(k.String()+"\n")); err != nil {
			return k, err
		}
		return k, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return node.Key{}, fmt.Errorf("нет ключа подключения: добавьте сервер в панели и запустите агента с ключом (%s=eva1_… или --key)", envAgentKey)
	}
	if err != nil {
		return node.Key{}, err
	}
	return node.ParseKey(string(b))
}

type agent struct {
	dir     string
	log     *slog.Logger
	src     *node.Source
	pn      *panel.Panel
	cores   *cores
	apiAddr string

	mu sync.Mutex // применение состояния

	tmu     sync.Mutex // трафик
	pending map[string]xray.Traffic
	batch   string
}

// pendingTraffic — неподтверждённый панелью трафик на диске: переживает
// перезапуск агента.
type pendingTraffic struct {
	Batch   string                  `json:"batch"`
	Traffic map[string]xray.Traffic `json:"traffic"`
}

func (a *agent) load() error {
	var st node.State
	switch b, err := os.ReadFile(filepath.Join(a.dir, agentStateFile)); {
	case err == nil:
		if err := json.Unmarshal(b, &st); err != nil {
			return fmt.Errorf("%s: %w", agentStateFile, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	a.src.Set(st)
	a.pending = map[string]xray.Traffic{}
	if b, err := os.ReadFile(filepath.Join(a.dir, agentTrafficFile)); err == nil {
		var p pendingTraffic
		if json.Unmarshal(b, &p) == nil && p.Traffic != nil {
			a.pending, a.batch = p.Traffic, p.Batch
		}
	}
	return nil
}

// collect забирает трафик из ядер в неподтверждённый (до остановки Xray
// и по запросу панели).
func (a *agent) collect(ctx context.Context) {
	a.tmu.Lock()
	defer a.tmu.Unlock()
	a.collectLocked(ctx)
}

func (a *agent) collectLocked(ctx context.Context) {
	t, err := a.pn.CollectLocal(ctx)
	if err != nil {
		a.log.Warn("трафик", "err", err)
	}
	added := false
	for id, v := range t {
		if v.Uplink == 0 && v.Downlink == 0 {
			continue
		}
		p := a.pending[id]
		p.Uplink += v.Uplink
		p.Downlink += v.Downlink
		a.pending[id] = p
		added = true
	}
	if added {
		a.savePending()
	}
}

func (a *agent) savePending() {
	b, _ := json.Marshal(pendingTraffic{Batch: a.batch, Traffic: a.pending})
	if err := writeFileAtomic(filepath.Join(a.dir, agentTrafficFile), b); err != nil {
		a.log.Warn("трафик не сохранён на диск", "err", err)
	}
}

func (a *agent) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/state", a.putState)
	mux.HandleFunc("POST /v1/traffic", a.traffic)
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) { writeAgentJSON(w, http.StatusOK, a.status()) })
	mux.HandleFunc("GET /v1/system", a.system)
	mux.HandleFunc("GET /v1/xray/logs", func(w http.ResponseWriter, r *http.Request) {
		lines := []string{}
		if p := a.cores.x.Process; p != nil {
			lines = p.Logs()
		}
		writeAgentJSON(w, http.StatusOK, map[string][]string{"lines": lines})
	})
	return mux
}

func (a *agent) status() node.Status {
	x := a.cores.x
	st := node.Status{Version: buildinfo.Version, AWG: a.cores.awgStatuses(), Certs: a.pn.CertStatuses(context.Background())}
	st.Xray.Installed = x.Version != ""
	st.Xray.Version = x.Version
	if x.Process != nil {
		st.Xray.State = x.Process.State()
	}
	if x.Problem != nil {
		st.Xray.Problem = x.Problem()
	}
	return st
}

// putState — новое состояние от панели: на диск, затем конфиг Xray (если
// изменился — с проверкой и откатом) и сверка пользователей и пиров.
func (a *agent) putState(w http.ResponseWriter, r *http.Request) {
	var st node.State
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20))
	if err := dec.Decode(&st); err != nil {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "состояние: " + err.Error()})
		return
	}
	for _, in := range st.Inbounds {
		if err := in.Validate(); err != nil {
			writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(st)
	if err := writeFileAtomic(filepath.Join(a.dir, agentStateFile), b); err != nil {
		writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"error": "состояние не записано: " + err.Error()})
		return
	}
	a.src.Set(st)
	a.pn.NodeID = st.NodeID
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	res := node.PushResult{}
	if a.configChanged(st) {
		if err := a.pn.ApplyLocal(ctx); err != nil {
			res.ApplyError = err.Error()
		}
	} else if err := a.pn.SyncLocal(ctx); err != nil {
		res.SyncError = err.Error()
	}
	res.Status = a.status()
	writeAgentJSON(w, http.StatusOK, res)
}

// configChanged — конфиг Xray из новых инбаундов отличается от работающего.
func (a *agent) configChanged(st node.State) bool {
	c := a.cores.core
	if c.proc == nil {
		return a.cores.mgr != nil // только AmneziaWG: ApplyLocal = его сверка
	}
	o := inbound.Options{APIAddr: a.apiAddr, Custom: st.XrayCustom}
	if a.pn.Certs != nil {
		o.Certs = a.pn.Certs
	}
	cfg, err := inbound.Build(o, st.Inbounds)
	if err != nil {
		return true // ApplyLocal вернёт ошибку
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.cfg) != string(cfg)
}

// traffic — POST /v1/traffic: подтверждённая порция забывается, к
// остальному добавляется свежий трафик ядер, всё вместе уходит под новой
// порцией. Неподтверждённое не теряется и не повторяется дважды: панель
// записывает порцию и её номер одной транзакцией.
func (a *agent) traffic(w http.ResponseWriter, r *http.Request) {
	var req node.TrafficRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.tmu.Lock()
	defer a.tmu.Unlock()
	if a.batch != "" && req.Ack == a.batch {
		a.pending = map[string]xray.Traffic{}
		a.batch = ""
	}
	a.collectLocked(r.Context())
	res := node.TrafficResponse{Traffic: map[string]xray.Traffic{}}
	if len(a.pending) > 0 {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		a.batch = hex.EncodeToString(b)
		a.savePending()
		res.Batch, res.Traffic = a.batch, a.pending
	} else if a.batch != "" {
		a.batch = ""
		a.savePending()
	}
	writeAgentJSON(w, http.StatusOK, res)
}

// system — занятые порты и подсети (их проверяет панель для новых
// подключений). Порты своих инбаундов и интерфейсов тоже в списке: панель
// сверяет их со своей базой раньше.
func (a *agent) system(w http.ResponseWriter, r *http.Request) {
	writeAgentJSON(w, http.StatusOK, node.System{TCP: sorted(sysnet.Ports("tcp")), UDP: sorted(sysnet.Ports("udp")), Nets: sysnet.Networks()})
}

func sorted(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func writeAgentJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeFileAtomic — файл 0600 через временный и rename.
func writeFileAtomic(path string, data []byte) error {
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

// healthcheck — для HEALTHCHECK Docker-образа: у агента (есть agent.key)
// принимает ли соединения его порт, у панели — отвечает ли /api/health.
func healthcheck(ctx context.Context, cfg *config.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if _, err := os.Stat(filepath.Join(cfg.DataDir, agentKeyFile)); err == nil {
		listen := os.Getenv(envAgentListen)
		if listen == "" {
			listen = fmt.Sprintf("0.0.0.0:%d", node.DefaultPort)
		}
		_, port, err := net.SplitHostPort(listen)
		if err != nil {
			return err
		}
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			return fmt.Errorf("агент не слушает порт %s: %w", port, err)
		}
		return c.Close()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, config.LocalURL(cfg.Listen)+"/api/health", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("панель: %s", resp.Status)
	}
	return nil
}
