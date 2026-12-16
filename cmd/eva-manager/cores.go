package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/lyovkindanil/Eva_Manager/internal/acme"
	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/config"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/panel"
	"github.com/lyovkindanil/Eva_Manager/internal/server"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// cores — ядра этого сервера: Xray (под supervisor) и процессы
// AmneziaWG. Общие для панели (`serve`) и агента (`agent`).
type cores struct {
	x    server.Xray
	core *supervisor
	mgr  *awg.Manager
}

// startCores запускает Xray с конфигом из inbs и менеджер AmneziaWG и
// подключает их к pn (API, Core, AWG). Нет Xray — работает без него и
// объясняет причину в x.Problem. beforeStop вызывается перед каждой
// остановкой Xray, пока он жив (забрать трафик).
func startCores(ctx context.Context, cfg *config.Config, log *slog.Logger, pn *panel.Panel,
	inbs []inbound.Inbound, beforeStop func(context.Context)) (*cores, error) {
	core := &supervisor{log: log}
	cs := &cores{core: core, x: server.Xray{Problem: core.problem}}
	if bin, err := xray.FindBin(cfg.XrayBin); err != nil {
		core.setProblem("Xray не найден: укажите путь в EVA_XRAY_BIN или установите xray в PATH")
		log.Warn("xray не найден, работаю без ядра", "err", err)
	} else if v, err := xray.Version(ctx, bin); err != nil {
		core.setProblem("Xray не запускается: " + err.Error())
		log.Error("xray", "err", err)
	} else {
		x := &cs.x
		x.Version = v
		x.Process = xray.NewProcess(bin, filepath.Join(cfg.DataDir, "xray", "config.json"))
		if x.API, err = xray.Dial(cfg.XrayAPI); err != nil {
			return nil, err
		}
		pn.APIAddr = cfg.XrayAPI
		if pn.Certs, err = acme.New(filepath.Join(cfg.DataDir, "acme"), log); err != nil {
			x.API.Close()
			return nil, err
		}
		base, err := pn.BuildConfig(ctx, inbs)
		if err != nil {
			x.API.Close()
			return nil, err
		}
		core.proc = x.Process
		core.cfg = base
		log.Info("xray", "version", v, "bin", bin)

		// Supervisor как Core даёт горячее применение конфига без
		// перезапуска процесса.
		pn.API, pn.Core, pn.APIAddr = x.API, core, cfg.XrayAPI
		core.onStart = func(ctx context.Context) {
			if err := pn.SyncLocal(ctx); err != nil {
				log.Warn("пользователи после запуска ядра", "err", err)
			}
		}
		core.beforeStop = beforeStop
		core.wg.Add(2)
		go core.run(ctx)
		// Let's Encrypt: выпуск и продление; новый сертификат — новый конфиг.
		go func() {
			defer core.wg.Done()
			pn.Certs.Run(ctx, pn.ACMEDomains, func(ctx context.Context) {
				if err := pn.ApplyLocal(ctx); err != nil {
					log.Warn("конфиг с новым сертификатом", "err", err)
				}
			})
		}()
	}

	// AmneziaWG: по процессу `eva-manager awg-run` на интерфейс.
	if runtime.GOOS == "linux" {
		self, err := os.Executable()
		if err != nil {
			cs.close()
			return nil, err
		}
		// eva-awg рядом — копия бинарника с CAP_NET_ADMIN (так в
		// Docker-образе): права на сеть получает только процесс
		// интерфейса, сама панель работает без них.
		if p := filepath.Join(filepath.Dir(self), "eva-awg"); fileExists(p) {
			self = p
		}
		cs.mgr = &awg.Manager{Bin: self, SocketDir: cfg.AWGSocketDir, Log: log, OnUp: pn.PushAWG}
		pn.AWG = cs.mgr
	}
	return cs, nil
}

// close останавливает процессы AmneziaWG и закрывает API Xray (сам Xray
// останавливает core.stop).
func (cs *cores) close() {
	if cs.mgr != nil {
		cs.mgr.Stop()
	}
	if cs.x.API != nil {
		cs.x.API.Close()
	}
}

// awgStatuses — состояние интерфейсов; nil — AmneziaWG недоступен.
func (cs *cores) awgStatuses() []awg.Status {
	if cs.mgr == nil {
		return []awg.Status{}
	}
	return cs.mgr.Statuses()
}
