// Package panel связывает базу с ядрами узла — Xray и AmneziaWG: держит в
// них нужных пользователей, раз в 30 секунд забирает их трафик и
// применяет лимиты и сроки.
package panel

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/lyovkindanil/Eva_Manager/internal/acme"
	"github.com/lyovkindanil/Eva_Manager/internal/awg"
	"github.com/lyovkindanil/Eva_Manager/internal/inbound"
	"github.com/lyovkindanil/Eva_Manager/internal/store"
	"github.com/lyovkindanil/Eva_Manager/internal/xray"
)

// Tick — период сборщика трафика. Отключение по лимиту или сроку случается
// не позже чем через Tick после события — в рамках требования MVP
// «не позже чем через 1 минуту».
const Tick = 30 * time.Second

// XrayAPI — часть gRPC API Xray, нужная панели (интерфейс для тестов).
type XrayAPI interface {
	// AddUser — secret: uuid VLESS или пароль Hysteria2 (тот же uuid).
	AddUser(ctx context.Context, tag, protocol, email, secret string) error
	RemoveUser(ctx context.Context, tag, email string) error
	InboundUsers(ctx context.Context, tag string) ([]string, error)
	UserTraffic(ctx context.Context, reset bool) (map[string]xray.Traffic, error)
}

// Core — владелец работающего ядра: применяет конфиг с проверкой и
// откатом (интерфейс для тестов).
type Core interface {
	Apply(ctx context.Context, config []byte) error
}

// Source — откуда узел берёт инбаунды и активных пользователей: база
// панели (*store.Store) или состояние, присланное агенту (node.Source).
type Source interface {
	Inbounds(ctx context.Context, nodeID string) ([]inbound.Inbound, error)
	// XrayCustom — дополнительный конфиг Xray администратора.
	XrayCustom(ctx context.Context) (string, error)
	ActiveUsersForInbound(ctx context.Context, inboundID string) ([]store.User, error)
	AWGInterfaces(ctx context.Context, nodeID string) ([]awg.Interface, error)
	ActiveAWGPeers(ctx context.Context, interfaceID string) ([]awg.Peer, error)
	AWGPeerUsers(ctx context.Context, interfaceID string) (map[string]string, error)
}

// Panel — база панели плюс работающие на этом сервере ядра — Xray и
// интерфейсы AmneziaWG — и агенты остальных серверов (Remotes).
//
// Методы *Local работают только с ядрами этого сервера; их же вызывает
// агент, у которого вместо базы — Source с присланным состоянием.
type Panel struct {
	// Store — база панели; на агенте nil.
	Store *store.Store
	// Source — источник данных для ядер этого сервера; nil — Store.
	Source Source
	// Remotes — агенты других серверов; nil — только этот сервер.
	Remotes *Remotes
	// API — gRPC Xray; nil — Xray не найден, работает только AmneziaWG.
	API XrayAPI
	// Core — горячее применение конфига; nil — недоступно (ядром
	// управляет кто-то другой).
	Core Core
	// APIAddr — адрес gRPC API Xray, нужен для сборки конфига.
	APIAddr string
	// Certs — сертификаты Let's Encrypt инбаундов этого сервера; nil —
	// инбаунды с Let's Encrypt в конфиг не попадают.
	Certs  *acme.Manager
	NodeID string
	Log    *slog.Logger
	// AWG — процессы AmneziaWG; nil — AmneziaWG недоступен (не Linux).
	AWG AWGRuntime
	// Now — часы (в тестах подменяются); nil — time.Now.
	Now func() time.Time

	awgMu   sync.Mutex
	awgSeen map[string]*awgCounters
	// applyMu — сборка и применение конфига по одному: иначе конфиг,
	// собранный раньше (например, до выпуска сертификата), мог бы лечь
	// поверх свежего.
	applyMu sync.Mutex
}

func (p *Panel) src() Source {
	if p.Source != nil {
		return p.Source
	}
	return p.Store
}

// managed — ядрами этого сервера управляет панель.
func (p *Panel) managed() bool { return p.Core != nil || p.AWG != nil }

func (p *Panel) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Panel) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// ApplyConfig применяет конфиг на всех серверах: на этом (ApplyLocal) и
// на серверах агентов. Ошибки серверов собираются вместе, с их именами.
func (p *Panel) ApplyConfig(ctx context.Context) error {
	var errs []error
	if p.managed() || !p.Remotes.Any(ctx) {
		errs = append(errs, p.ApplyLocal(ctx))
	}
	errs = append(errs, p.Remotes.PushAll(ctx))
	return errors.Join(errs...)
}

// ApplyLocal собирает конфиг Xray из инбаундов базы и применяет его к
// ядру без перезапуска панели. Попытка — успешная или нет — пишется в
// историю версий: последняя с TestOK — рабочая, по ней делается откат.
// При успехе сверяет пользователей с новым ядром (инбаунды могли
// появиться или исчезнуть).
func (p *Panel) ApplyLocal(ctx context.Context) error {
	if !p.managed() {
		return errors.New("ядро не управляется панелью, применение недоступно")
	}
	if p.Core == nil {
		return p.syncAWG(ctx)
	}
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	inbounds, err := p.src().Inbounds(ctx, p.NodeID)
	if err != nil {
		return err
	}
	config, err := p.BuildConfig(ctx, inbounds)
	if err != nil {
		return err
	}
	applyErr := p.Core.Apply(ctx, config)
	output := ""
	if applyErr != nil {
		output = applyErr.Error()
	}
	if p.Store != nil {
		if _, err := p.Store.SaveConfigVersion(ctx, p.NodeID, string(config), applyErr == nil, output); err != nil {
			p.log().Warn("версия конфига не записана", "err", err)
		}
	}
	if applyErr != nil {
		if p.AWG != nil {
			return errors.Join(applyErr, p.syncAWG(ctx))
		}
		return applyErr
	}
	p.log().Info("конфиг применён к ядру", "inbounds", len(inbounds))
	return p.SyncLocal(ctx)
}

// BuildConfig — конфиг Xray этого сервера из инбаундов и дополнительного
// конфига администратора.
func (p *Panel) BuildConfig(ctx context.Context, inbounds []inbound.Inbound) ([]byte, error) {
	custom, err := p.src().XrayCustom(ctx)
	if err != nil {
		return nil, err
	}
	o := inbound.Options{APIAddr: p.APIAddr, Custom: custom}
	if p.Certs != nil {
		o.Certs = p.Certs
		for _, in := range inbounds {
			p.inConfig(in) // новый домен — выпустить, не дожидаясь минуты
		}
	}
	return inbound.Build(o, inbounds)
}

// inConfig — инбаунд есть в конфиге Xray: включён и, если ему нужен
// сертификат Let's Encrypt, тот уже выпущен.
func (p *Panel) inConfig(in inbound.Inbound) bool {
	if !in.Enabled {
		return false
	}
	if d := in.ACMEDomain(); d != "" {
		_, _, ok := p.Certs.Cert(d)
		if !ok {
			p.Certs.Kick() // выпустить, не дожидаясь минуты
		}
		return ok
	}
	return true
}

// ACMEDomains — домены включённых инбаундов этого сервера, которым нужен
// сертификат Let's Encrypt.
func (p *Panel) ACMEDomains(ctx context.Context) []string {
	inbounds, err := p.src().Inbounds(ctx, p.NodeID)
	if err != nil {
		p.log().Warn("инбаунды для Let's Encrypt", "err", err)
		return nil
	}
	var out []string
	for _, in := range inbounds {
		if d := in.ACMEDomain(); d != "" && in.Enabled {
			out = append(out, d)
		}
	}
	return out
}

// CertStatuses — сертификаты Let's Encrypt этого сервера.
func (p *Panel) CertStatuses(ctx context.Context) []acme.Status {
	if p.Certs == nil {
		return []acme.Status{}
	}
	return p.Certs.Statuses(p.ACMEDomains(ctx))
}

// SyncUsers сверяет пользователей с ядрами всех серверов: этого
// (SyncLocal) и серверов агентов (им уходит новое состояние).
func (p *Panel) SyncUsers(ctx context.Context) error {
	return errors.Join(p.SyncLocal(ctx), p.Remotes.PushAll(ctx))
}

// SyncLocal сверяет пользователей каждого включённого инбаунда с базой:
// добавляет активных, убирает остальных (выключенных, истёкших, с
// исчерпанным лимитом, удалённых или потерявших доступ к инбаунду).
// Идемпотентно: ответы Xray «уже есть» и «не найден» — не ошибки.
// То же для пиров AmneziaWG; заодно запускает и останавливает процессы
// интерфейсов по базе.
func (p *Panel) SyncLocal(ctx context.Context) error {
	var errs []error
	if p.AWG != nil {
		if err := p.syncAWG(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if p.API == nil {
		return errors.Join(errs...)
	}
	inbounds, err := p.src().Inbounds(ctx, p.NodeID)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, in := range inbounds {
		if !p.inConfig(in) {
			continue
		}
		if err := p.syncInbound(ctx, in); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Panel) syncInbound(ctx context.Context, in inbound.Inbound) error {
	users, err := p.src().ActiveUsersForInbound(ctx, in.ID)
	if err != nil {
		return err
	}
	want := make(map[string]string, len(users)) // email (id) → uuid
	for _, u := range users {
		want[u.ID] = u.UUID
	}
	tag := in.Tag()
	have, err := p.API.InboundUsers(ctx, tag)
	if err != nil && in.ACMEDomain() != "" && xray.IsHandlerNotFound(err) {
		// Сертификат только что выпущен, конфиг с инбаундом вот-вот
		// применится (acme.Manager.Run) — тогда и сверим.
		return nil
	}
	if err != nil {
		return err
	}
	for _, email := range have {
		if _, ok := want[email]; ok {
			continue
		}
		if err := p.API.RemoveUser(ctx, tag, email); err != nil && !xray.IsUserNotFound(err) {
			return err
		}
		p.log().Info("пользователь убран из ядра", "inbound", in.Name, "id", email)
	}
	for email, uuid := range want {
		if slices.Contains(have, email) {
			continue
		}
		if err := p.API.AddUser(ctx, tag, in.UserProtocol(), email, uuid); err != nil && !xray.IsUserExists(err) {
			return err
		}
		p.log().Info("пользователь добавлен в ядро", "inbound", in.Name, "id", email)
	}
	return nil
}

// CollectLocal забирает из ядер этого сервера приращения трафика с
// прошлого вызова (счётчики Xray сбрасываются) по id пользователей.
// Ошибка одного интерфейса AmneziaWG не мешает вернуть остальное.
func (p *Panel) CollectLocal(ctx context.Context) (map[string]xray.Traffic, error) {
	traffic := map[string]xray.Traffic{}
	if p.API != nil {
		t, err := p.API.UserTraffic(ctx, true)
		if err != nil {
			return traffic, err
		}
		traffic = t
	}
	var err error
	if p.AWG != nil {
		err = p.collectAWG(ctx, traffic)
	}
	return traffic, err
}

// CollectOnce — один тик сборщика: забрать трафик со всех серверов
// (здесь — со сбросом счётчиков, у агентов — с подтверждением),
// записать в базу, пересчитать статусы и при изменениях сразу сверить
// пользователей с ядрами. Недоступный сервер не мешает учесть остальные.
func (p *Panel) CollectOnce(ctx context.Context) error {
	var errs []error
	if p.managed() || p.API != nil {
		traffic, err := p.CollectLocal(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		day := p.now().UTC().Format("2006-01-02")
		if err := p.Store.AddTraffic(ctx, p.NodeID, "", day, traffic); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	errs = append(errs, p.Remotes.CollectAll(ctx, p.now()))
	// Статусы пересчитываются по фактам: продление (сброс трафика, новый
	// срок) само возвращает пользователя в строй.
	users, err := p.Store.Users(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	now := p.now()
	changed := false
	for _, u := range users {
		if st := u.ComputeStatus(now); st != u.Status {
			if err := p.Store.SetUserStatus(ctx, u.ID, st); err != nil {
				return errors.Join(append(errs, err)...)
			}
			p.log().Info("статус пользователя", "name", u.Name, "status", st)
			changed = true
		}
	}
	if changed {
		errs = append(errs, p.SyncUsers(ctx))
	}
	return errors.Join(errs...)
}

// Run — цикл сборщика до отмены ctx: SyncLocal при старте (с повторами,
// пока ядро не поднимется; недоступные агенты не держат старт), дальше
// сверка и сбор каждые Tick. Попутно
// ловит перезапуск ядра: после него список пользователей пуст, и
// SyncUsers возвращает всех на место.
func (p *Panel) Run(ctx context.Context) {
	for {
		if err := p.SyncLocal(ctx); err == nil {
			break
		} else {
			p.log().Warn("сверка с ядром: повторю", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	if err := p.Remotes.PushAll(ctx); err != nil {
		p.log().Warn("серверы", "err", err)
	}
	tick := time.NewTicker(Tick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := p.SyncUsers(ctx); err != nil {
			p.log().Warn("сверка с ядром", "err", err)
		}
		if err := p.CollectOnce(ctx); err != nil {
			p.log().Warn("сбор трафика", "err", err)
		}
	}
}
