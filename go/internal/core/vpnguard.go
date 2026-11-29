package core

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/cleanup"
	"remoteagents/internal/platform"
	"remoteagents/internal/singbox"
)

// tunGuard — сторож VPN (N1b, отдельный процесс sing-box) и ЛВС (N2, общий sing-box с каналом). Только события: старт сети, смена сети, падение sing-box с TUN,
// команда /vpn, итог apply. Fail-open VPN: 1-я неудача — один повтор, 2-я — перезапуск без TUN (канал важнее), 3-я — off.
// ЛВС: упала с TUN — выключается до смены сети/настроек. Всё, что поднято, снимается выходом/падением ядра (cleanup по трейсам).
type tunGuard struct {
	c  *core
	mu sync.Mutex // одна операция за раз

	mode          string // текущий режим VPN (конфиг или /vpn)
	fails         int
	vpnState      string // off | up | failopen | foreign | error
	vpnWhy        string
	lanWant       string // набор подсетей ЛВС, который нужен сейчас (после уступки чужим маршрутам)
	lanApplied    string // набор, с которым поднят TUN ЛВС ("" — не знаем)
	lanState      string // off | up | skipped-v2 | no-subnets | error
	lanWhy        string
	lastForeign   string                                                  // последний чужой VPN, о котором писали в журнал
	underlay      string                                                  // адаптер, через который реально идёт трафик к нашему серверу (поверх чего работает VPN)
	split         atomic.Int32                                            // длина нарезки route_address VPN (этап 1b), 0 — стандартные 0/1
	bypass        string                                                  // адаптер, куда уходят пробы мимо нашего TUN после нарезки ("" — нет)
	blocked       atomic.Bool                                             // этап 3a: VPN перекрывает интернет (vpn.lockExit + сбой/непроверенный выход); читается при сборке конфига VPN
	pfh           pfHolder                                                // этап 4: pf-якорь галочки (macOS)
	pfWhy         string                                                  // почему pf-блок не действует (— действует или не нужен)
	vpnWasUp      bool                                                    // VPN хоть раз реально поднялся за жизнь ядра: только после этого сбои сохраняют off в конфиг
	prevExit      <-chan struct{}                                         // событие «прежнее ядро вышло» (handover): оно ещё могло держать адаптеры TUN; nil — прежнего нет
	prevArmed     bool                                                    // повтор по выходу прежнего ядра уже взведён (один раз за жизнь ядра)
	prevDeadline  time.Duration                                           // дедлайн ожидания выхода прежнего ядра (0 — prevCoreWait)
	onPrevExit    func(context.Context)                                   // тесты: подмена повтора (по умолчанию reconcile)
	lanOff        bool                                                    // ЛВС выключена после падения до смены сети
	cleanOnce     sync.Once                                               // чистка мёртвых адаптеров перед первым подъёмом TUN — один раз за жизнь ядра
	cleanFn       func(context.Context, []string) (cleanup.Report, error) // тесты: подмена RemoveDeadTunDevices
	cleanMu       sync.Mutex                                              // чистка мёртвых адаптеров и открытие TUN не идут одновременно (иначе чистка рвёт открытие: «already exists / Element not found»)
	adRetried     map[string]bool                                         // vpn|lan: повтор по исчезновению своего адаптера уже был (сбрасывается подъёмом TUN)
	adDeadline    time.Duration                                           // дедлайн ожидания исчезновения своего адаптера (0 — adapterWait)
	watchFn       func(context.Context) <-chan struct{}                   // тесты: подмена platform.WatchIfaces (события интерфейсов без фильтра)
	removeFn      func(context.Context, string) error                     // тесты: подмена cleanup.RemoveTunByName
	onAdapterFree func(context.Context)                                   // тесты: подмена повтора (по умолчанию reconcile)
	exitBusy      atomic.Bool                                             // проверка выхода уже идёт
	exitPending   atomic.Value                                            // string: причина отложенной проверки, пришедшей во время идущей
	bridgesReady  atomic.Bool                                             // мост выбран (проба туннеля прошла) — с этого момента проверка выхода осмысленна
	bridgeBusy    atomic.Bool                                             // замер группы по жалобе уже идёт (debounce B: пачка жалоб — один замер)
	exitDead      atomic.Bool                                             // отказ (б): сервер (мост) доступен, выход 104 не работает; мосты не исключаются
	dnsDirect     atomic.Bool                                             // запасной прямой DNS при неподтверждённом выходе (без lockExit)
	exit          atomic.Value                                            // exitResult, последний итог проверки выхода
	inst          string                                                  // тесты: экземпляр вместо c.clean.Instance()
	exclMu        sync.Mutex
	excl          map[string]bool // мосты, исключённые из vpn-out после неверного выхода/провала пробы
	exclTries     int
	snap          atomic.Value // map[string]any, последний снимок для Status
	isAdmin       func() bool  // права для TUN (root/администратор); nil — не проверять (тесты); в ядре — plat.IsAdmin
	noAdminNote   bool         // уведомление о нехватке прав уже показано
}

// NeedAdminWhy — причина, когда TUN нельзя поднять без прав.
const NeedAdminWhy = "нужны права администратора (root)"

// canTUN — есть ли права на TUN. Нет — запись в журнал ошибок и одно уведомление; канал (без TUN) работает дальше.
func (g *tunGuard) canTUN(what string) bool {
	if g.isAdmin == nil || g.isAdmin() {
		g.noAdminNote = false
		return true
	}
	g.c.log.Error("tun.need-admin", "what", what, "why", NeedAdminWhy)
	if !g.noAdminNote {
		g.noAdminNote = true
		platform.Notify("RemoteAgents", what+" не включён: "+NeedAdminWhy)
	}
	return false
}

// status читает снимок без mu: Status() вызывается из event() под mu.
func (g *tunGuard) status() map[string]any {
	if v, ok := g.snap.Load().(map[string]any); ok {
		return v
	}
	return map[string]any{"mode": "off", "state": "off", "fails": 0, "lan": map[string]any{"state": "off"}}
}

func (g *tunGuard) event(name string, kv ...any) {
	g.c.log.Info(name, kv...)
	switch name {
	case "vpn.fail", "vpn.failopen", "vpn.off", "vpn.blocked":
		for i := 0; i+1 < len(kv); i += 2 {
			if k, _ := kv[i].(string); k == "why" {
				if w, ok := kv[i+1].(string); ok {
					g.c.noteTrialFailure(w)
				}
			}
		}
	}
	st := g.statusLocked()
	g.snap.Store(st)
	g.c.publish("vpn", st)
	g.c.publishStatus()
}

// statusLocked — status без повторного захвата mu (вызывается под mu).
func (g *tunGuard) statusLocked() map[string]any {
	st := map[string]any{"mode": g.mode, "state": g.vpnState, "reason": g.vpnWhy, "fails": g.fails,
		"lan": map[string]any{"state": g.lanState, "reason": g.lanWhy}}
	if g.underlay != "" {
		st["underlay"] = g.underlay
	}
	if n := g.split.Load(); n > 0 {
		st["split"] = "/" + strconv.Itoa(int(n))
	}
	if g.bypass != "" {
		st["bypass"] = g.bypass
	}
	if g.lastForeign != "" {
		st["foreign"] = g.lastForeign
	}
	if r, ok := g.exit.Load().(exitResult); ok {
		st["exit"] = r
	}
	if g.exitDead.Load() {
		st["cause"] = "exit104" // сервер доступен, выход 104 не работает (в отличие от «мосты недоступны»)
	}
	if g.c.cfg != nil && g.c.cfg.VPN.DNSViaServer {
		st["dns"] = true
	}
	if k := vpnBannerKind(g.mode, g.vpnState, g.lock()); k != "" {
		if g.exitDead.Load() {
			if k == BannerBlocked {
				k = BannerExitDeadBlocked
			} else {
				k = BannerExitDeadDirect
			}
		}
		st["banner"] = map[string]any{"kind": k, "text": VPNBannerText(k)}
	}
	if g.lock() {
		st["lock"] = true
		st["blocked"] = g.blocked.Load()
		if g.pfWhy != "" {
			st["pfWarn"] = g.pfWhy
		}
	}
	return st
}

// lock — включена галочка «выход только через наш адрес» (vpn.lockExit).
func (g *tunGuard) lock() bool { return g.c.cfg != nil && g.c.cfg.VPN.LockExit }

func (g *tunGuard) adapter(part string) string {
	inst := g.inst
	if inst == "" && g.c.clean != nil {
		inst = g.c.clean.Instance()
	}
	return singbox.AdapterName(inst, part)
}

func hasIface(ifs []api.Iface, name string) bool {
	for _, f := range ifs {
		if strings.EqualFold(f.Name, name) {
			return true
		}
	}
	return false
}

// vpnUnderlay — «нижний» адаптер VPN сейчас: куда ОС ведёт трафик к серверу (чужой VPN или физический адаптер).
// Адрес сервера запоминается: DNS недоступен — берём прошлый. Узлов нет — прежнее поведение (PhysicalInterface).
func (c *core) vpnUnderlay() string {
	addr := c.vpnAddr()
	if n := platform.RouteUnderlay(addr); n != "" {
		c.underMu.Lock()
		c.underIface = n
		c.underMu.Unlock()
		return n
	}
	// Маршрут к серверу ведёт в наш TUN (адрес не исключён) — прежний «нижний» адаптер, а не физический: иначе под Happ
	// VPN перепривяжется с happ-tun на Wi-Fi.
	c.underMu.Lock()
	last := c.underIface
	c.underMu.Unlock()
	if last != "" && addr != "" {
		return last
	}
	return platform.PhysicalInterface()
}

// vpnForeign — наш VPN идёт поверх чужого: маршрут ОС к серверу ведёт в чужой VPN-интерфейс (при нашем TUN ForeignVPN() пуст).
func (c *core) vpnForeign() bool {
	return platform.ForeignUnderlay(c.vpnAddr()) != "" || c.plat.ForeignVPN() != ""
}

// vpnPathRank — пути канала, прошедшие свежий замер, победитель первым (событие замера, без опросов).
func (c *core) vpnPathRank() []string {
	if ch, ok := c.getCh().(interface{ PathRank() []string }); ok {
		return ch.PathRank()
	}
	return nil
}

func (c *core) vpnAddr() string {
	addr := singbox.VPNServerAddr(c.cfg)
	c.underMu.Lock()
	if addr == "" {
		addr = c.underAddr
	} else {
		c.underAddr = addr
	}
	c.underMu.Unlock()
	return addr
}

// reconcile приводит процессы sing-box к желаемому состоянию; reason — событие-причина (в журнал).
// VPN — отдельный процесс (vsb): включение/выключение/падение не трогает sing-box канала и ЛВС (sb).
func (g *tunGuard) reconcile(ctx context.Context, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.c
	sb, vsb := c.getSb(), c.getVpnSb()
	if (isNil(sb) && isNil(vsb)) || c.cfg == nil || !c.f.Mode.AllowsTun() {
		return
	}
	ifs, _ := c.plat.Interfaces()
	wantVPN := false
	if reason == "net-changed" || reason == "foreign-changed" {
		g.exclReset(true) // сеть другая — прежний выбор мостов недействителен
	}

	// VPN
	switch {
	case isNil(vsb):
		g.vpnState, g.vpnWhy = "off", ""
	case g.mode == "off":
		g.vpnState, g.vpnWhy = "off", ""
		g.blocked.Store(false) // выключенный VPN ничего не блокирует
		g.releasePF(ctx, "mode-off")
	case g.fails >= 3:
		g.vpnState, g.vpnWhy = "off", "три неудачные проверки — выключен до команды /vpn"
	case g.vpnState == "failopen" && reason != "net-changed" && reason != "foreign-changed" && reason != "vpn-cmd" && reason != "prev-exit" && reason != "adapter-free":
		// остаёмся без TUN до смены сети или команды
	default:
		// чужой VPN не мешает: наш работает поверх него (трафик к серверу идёт по маршрутам ОС, см. vpnUnderlay)
		fv := c.plat.ForeignVPN()
		if fv != g.lastForeign {
			g.lastForeign = fv // до event: событие публикует статус с новым значением
			g.event("vpn.over-foreign", "iface", fv, "mode", g.mode)
		}
		if fv == "" {
			g.resetSplit(ctx) // чужих маршрутов нет — нарезка не нужна (этап 1b)
		}
		wantVPN = true
		if g.lock() && !vsb.Effective().VPN {
			// Старт с галочкой: до проверки выхода интернет перекрыт (свой процесс программы ходит через vpn-out и проверяет адрес).
			g.blocked.Store(true)
			g.vpnState, g.vpnWhy = "blocked", "Интернет перекрыт: проверяю, что выход идёт через наш адрес"
		}
	}
	if !wantVPN {
		g.split.Store(0)
		g.bypass = ""
		g.blocked.Store(false)
	}

	// ЛВС (в общем sing-box вместе с каналом)
	wantLAN := false
	if !isNil(sb) && len(c.cfg.LAN) > 0 {
		nets, _ := singbox.LANSubnets(c.cfg, liveRoutes())
		fake := c.lanFakeDomains()
		g.lanWant = strings.Join(nets, ",") + "|fake:" + strings.Join(fake, ",") // смена набора fake-доменов — тоже один перезапуск ЛВС
		switch {
		case g.lanOff && reason != "net-changed" && reason != "vpn-cmd" && reason != "prev-exit" && reason != "adapter-free":
		case hasIface(ifs, "RA2-LAN"):
			g.lanState, g.lanWhy = "skipped-v2", "ЛВС уже держит Лаборатория v2 (RA2-LAN)"
			g.event("lan.skipped-v2")
		case len(nets) == 0 && len(fake) == 0:
			g.lanState, g.lanWhy = "no-subnets", "в конфиге нет подсетей клиники"
			g.event("lan.no-subnets")
		case c.getFw() == nil || c.getFw().InternalSocks() == "":
			g.lanState, g.lanWhy = "off", "нет внутреннего SOCKS"
		default:
			wantLAN = true
			g.lanOff = false
		}
	}

	var got api.Effective
	if !isNil(sb) {
		if reason == "vpn-cmd" {
			got.LAN = sb.Effective().LAN // смена режима VPN не трогает общий sing-box канала и ЛВС: любой Apply ЛВС перезапускает канал
		} else {
			got.LAN = g.applyLAN(ctx, sb, reason, wantLAN)
		}
	}
	vpnBad := ""
	if !isNil(vsb) {
		got.VPN, vpnBad = g.applyVPN(ctx, vsb, reason, wantVPN)
	}
	g.finish(got)
	g.syncPF(ctx, wantVPN, got.VPN)
	if vpnBad == NeedAdminWhy {
		// не сбой пробы: без прав TUN не поднять; счётчик неудач и режим не трогаем, канал работает
		g.vpnState, g.vpnWhy = "error", NeedAdminWhy
		g.blocked.Store(false)
		g.event("vpn.need-admin")
		return
	}
	if vpnBad != "" {
		if g.lock() {
			// Процесс VPN не запускается: перекрывать нечем (блок без туннеля — просто отрезанный интернет). С галочкой — сразу fail-open.
			g.failOpenLocked(ctx, "защита не действует: процесс VPN не запускается ("+vpnBad+")")
			return
		}
		g.failLocked(ctx, vpnBad)
		return
	}
	if wantVPN && got.VPN {
		go g.probe(ctx) // после успешной пробы — проверка выхода
	} else if reason == "net-changed" || reason == "foreign-changed" || reason == "vpn-cmd" {
		go g.checkExit(ctx, reason)
	}
}

// applyLAN — состояние ЛВС в общем sing-box; возвращает факт (поднят ли TUN ЛВС).
func (g *tunGuard) applyLAN(ctx context.Context, sb api.Singbox, reason string, want bool) bool {
	if want && !sb.Effective().LAN {
		g.cleanDeadTunOnce(ctx)
	}
	c := g.c
	if want && !sb.Effective().LAN && !g.canTUN("ЛВС") {
		g.lanOff, g.lanState, g.lanWhy = true, "error", NeedAdminWhy
		return false
	}
	if want != sb.Effective().LAN {
		err := g.applyLANOnce(ctx, sb, want)
		if err != nil {
			c.log.Error("lan.apply-failed", "reason", reason, "err", err.Error())
			g.lanOff = g.lanOff || want
			g.lanState, g.lanWhy = "error", sanitize(err.Error())
			g.armRetries(ctx, "lan")
			return sb.Effective().LAN
		}
	}
	got := sb.Effective().LAN
	if want && (!got || !hasIface(g.ifaces(), g.adapter("lan"))) {
		// адаптер мог держать прежнее ядро (handover): чистка своих мёртвых адаптеров и одна повторная попытка подъёма
		g.cleanDeadTun(ctx, "lan-missing")
		if err := g.applyLANOnce(ctx, sb, want); err != nil {
			c.log.Error("lan.apply-failed", "reason", reason, "err", err.Error())
		}
		got = sb.Effective().LAN
		if !got || !hasIface(g.ifaces(), g.adapter("lan")) {
			g.lanOff, g.lanState, g.lanWhy = true, "error", "TUN ЛВС не поднялся (адаптера "+g.adapter("lan")+" нет)"
			c.log.Error("lan.tun-missing", "reason", reason)
			g.armRetries(ctx, "lan")
			return false
		}
	}
	if got && want {
		// набор подсетей/fake-доменов изменился при поднятом TUN: route_address sing-box на лету не меняется — один перезапуск ЛВС
		if g.lanApplied != "" && g.lanApplied != g.lanWant {
			if err := g.applyLANOnce(ctx, sb, true); err != nil {
				c.log.Error("lan.apply-failed", "reason", reason, "err", err.Error())
			}
			got = sb.Effective().LAN
		}
		g.lanApplied = g.lanWant
	} else {
		g.lanApplied = ""
	}
	return got
}

// adapterWait — дедлайн ожидания исчезновения своего адаптера (A: одна операция).
const adapterWait = 20 * time.Second

// armRetries — подъём TUN не удался: повтор по событию выхода прежнего ядра и/или исчезновения своего адаптера. Под mu.
func (g *tunGuard) armRetries(ctx context.Context, part string) {
	g.armPrevRetry(ctx)
	g.armAdapterRetry(ctx, part)
}

// holdsTun — наш sing-box сейчас держит TUN этой части (тогда адаптер живой и трогать его нельзя).
func (g *tunGuard) holdsTun(part string) bool {
	if part == "lan" {
		sb := g.c.getSb()
		return !isNil(sb) && sb.Effective().LAN
	}
	vsb := g.c.getVpnSb()
	return !isNil(vsb) && vsb.Effective().VPN
}

// armAdapterRetry — TUN не поднялся, а свой адаптер (убитого процесса) ещё есть: ждём событие его исчезновения (уведомление ОС
// об интерфейсах, без опроса), затем один повтор reconcile. Не исчез за дедлайн — удаляем свой адаптер по имени и повторяем.
// Один раз до успешного подъёма этого TUN. Вызывается под mu; ожидание — в горутине.
func (g *tunGuard) armAdapterRetry(ctx context.Context, part string) {
	name := g.adapter(part)
	if name == "" || g.adRetried[part] || !hasIface(g.ifaces(), name) {
		return
	}
	if g.adRetried == nil {
		g.adRetried = map[string]bool{}
	}
	g.adRetried[part] = true
	d := g.adDeadline
	if d == 0 {
		d = adapterWait
	}
	g.c.log.Warn("tun.wait-adapter", "adapter", name, "deadline", d.String())
	go g.waitAdapterFree(ctx, part, name, d)
}

func (g *tunGuard) waitAdapterFree(ctx context.Context, part, name string, d time.Duration) {
	wctx, cancel := context.WithTimeout(ctx, d) // A: дедлайн ожидания события исчезновения адаптера
	defer cancel()
	watch := g.watchFn
	if watch == nil {
		watch = platform.WatchIfaces
	}
	ev := watch(wctx) // подписка до проверки: событие между ними не теряется
	gone := !hasIface(g.ifaces(), name)
wait:
	for !gone {
		select {
		case _, ok := <-ev:
			if !ok {
				break wait
			}
			gone = !hasIface(g.ifaces(), name)
		case <-wctx.Done():
			break wait
		}
	}
	if ctx.Err() != nil {
		return
	}
	if !gone && !g.holdsTun(part) {
		rm := g.removeFn
		if rm == nil {
			rm = cleanup.RemoveTunByName
		}
		err := rm(ctx, name)
		g.c.log.Warn("tun.adapter-removed", "adapter", name, "err", errText(err))
	}
	retry := g.onAdapterFree
	if retry == nil {
		retry = func(ctx context.Context) { g.reconcile(ctx, "adapter-free") }
	}
	retry(ctx)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// prevCoreWait — дедлайн ожидания выхода прежнего ядра (A: одна операция).
const prevCoreWait = 60 * time.Second

// armPrevRetry — подъём TUN не удался, а прежнее ядро ещё живо (держит адаптер): по событию его выхода один повтор reconcile.
// Вызывается под mu; ожидание — в горутине, без опроса.
func (g *tunGuard) armPrevRetry(ctx context.Context) {
	if g.prevExit == nil || g.prevArmed {
		return
	}
	select {
	case <-g.prevExit:
		return // уже вышло — повтор в том же проходе уже был
	default:
	}
	g.prevArmed = true
	d := g.prevDeadline
	if d == 0 {
		d = prevCoreWait
	}
	prev, retry := g.prevExit, g.onPrevExit
	if retry == nil {
		retry = func(ctx context.Context) { g.reconcile(ctx, "prev-exit") }
	}
	g.c.log.Warn("tun.wait-prev-core", "deadline", d.String())
	go func() {
		t := time.NewTimer(d) // timer-ok: A дедлайн ожидания выхода прежнего ядра
		defer t.Stop()
		select {
		case <-prev:
		case <-t.C:
		case <-ctx.Done():
			return
		}
		retry(ctx)
	}()
}

func (g *tunGuard) ifaces() []api.Iface {
	ifs, _ := g.c.plat.Interfaces()
	return ifs
}

func (g *tunGuard) applyLANOnce(ctx context.Context, sb api.Singbox, want bool) error {
	actx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	return g.applyTun(actx, sb, api.Effective{LAN: want})
}

// applyTun — Apply с подъёмом TUN не идёт одновременно с чисткой мёртвых адаптеров (cleanMu).
func (g *tunGuard) applyTun(ctx context.Context, sb api.Singbox, e api.Effective) error {
	if e.LAN || e.VPN {
		g.cleanMu.Lock()
		defer g.cleanMu.Unlock()
	}
	return sb.Apply(ctx, e)
}

// applyVPN — запуск/остановка процесса VPN; возвращает факт и причину неудачи ("" — нет).
func (g *tunGuard) applyVPN(ctx context.Context, vsb api.Singbox, reason string, want bool) (bool, string) {
	c := g.c
	if want && !vsb.Effective().VPN && !g.canTUN("VPN") {
		return false, NeedAdminWhy
	}
	if want != vsb.Effective().VPN {
		g.handoverBeforeVPN(ctx)
		if want {
			defer c.underlay() // старт нашего VPN меняет сеть под каналом
		} else {
			defer c.underlayOwn() // стоп своего VPN: канал проверяет живую сессию, идущую попытку подключения не рвёт
		}
		to := 40 * time.Second
		if want && g.lastForeign != "" {
			to = 15 * time.Second // рядом с чужим TUN открытие адаптера может повиснуть — не ждём долго
		}
		if !want {
			g.bridgesReady.Store(false)
		}
		actx, cancel := context.WithTimeout(ctx, to)
		if want {
			g.cleanDeadTunOnce(ctx) // один раз за жизнь ядра, фоном: убрать свои мёртвые адаптеры (иначе открытие рядом с чужим TUN виснет)
		}
		err := g.applyTun(actx, vsb, api.Effective{VPN: want})
		cancel()
		if err != nil && want {
			// ошибка открытия: чистка синхронно и одна повторная попытка подъёма
			g.cleanDeadTun(ctx, "open-failed")
			actx, cancel = context.WithTimeout(ctx, to)
			err = g.applyTun(actx, vsb, api.Effective{VPN: want})
			cancel()
		}
		if err != nil && want && g.lastForeign != "" {
			c.log.Error("vpn.apply-failed", "reason", reason, "err", err.Error())
			g.armRetries(ctx, "vpn")
			return vsb.Effective().VPN, "TUN VPN не открылся рядом с " + g.lastForeign
		}
		if err != nil && !want {
			// выключение обязано сработать (например, прошлая операция, переподключение при смене адаптера, держала замок): ещё одна попытка
			c.log.Error("vpn.stop-retry", "reason", reason, "err", err.Error())
			actx, cancel = context.WithTimeout(ctx, 40*time.Second)
			err = vsb.Apply(actx, api.Effective{VPN: false})
			cancel()
		}
		if err != nil {
			c.log.Error("vpn.apply-failed", "reason", reason, "err", err.Error())
			if want {
				g.armRetries(ctx, "vpn")
				return vsb.Effective().VPN, "apply: " + sanitize(err.Error())
			}
			return vsb.Effective().VPN, ""
		}
	}
	got := vsb.Effective().VPN
	if want {
		ifs, _ := c.plat.Interfaces()
		if !got || !hasIface(ifs, g.adapter("vpn")) {
			g.armRetries(ctx, "vpn")
			return false, "TUN VPN не поднялся (адаптера " + g.adapter("vpn") + " нет)"
		}
	}
	return got, ""
}

// finish — статусы по факту применённого состояния.
func (g *tunGuard) finish(got api.Effective) {
	if got.VPN {
		delete(g.adRetried, "vpn")
		g.vpnWasUp = true
		if !g.blocked.Load() {
			g.vpnState, g.vpnWhy = "up", ""
		}
		g.underlay = g.c.vpnUnderlay()
		if g.lastForeign != "" || g.c.vpnForeign() {
			if ph := platform.PhysicalInterface(); ph != "" {
				g.underlay = ph // мосты привязаны к физическому; чужой VPN рядом показывает st["foreign"]
			}
		}
	} else {
		g.underlay = ""
	}
	if got.LAN {
		delete(g.adRetried, "lan")
		g.lanState, g.lanWhy = "up", ""
	} else if g.lanState == "up" {
		g.lanState = "off"
	}
	platform.RefreshOwnIfaces(g.ifaces()) // macOS: имя utunN нашего TUN — по нашим адресам; сторож сети не считает его события сменой сети
	g.event("vpn.state", "vpn", g.vpnState, "lan", g.lanState)
}

// tunExitOK — трафик к адресу пробы действительно выходит через наш vpn-адаптер.
func (g *tunGuard) tunExitOK() (string, bool) {
	out := g.c.plat.ExitIface(singbox.VPNProbeAddr)
	return out, out != "" && strings.EqualFold(out, g.adapter("vpn"))
}

// probe — одна проверка туннеля (после включения): запрос к адресу не из РФ идёт через TUN → vpn-out.
func (g *tunGuard) probe(ctx context.Context) {
	g.exitDead.Store(false)
	g.bridgesReady.Store(false)
	// Сначала факт маршрута: HTTP-проба мимо туннеля (провайдерский IP) ничего не доказывает.
	// Этап 1b: 14 проб по /4; мимо TUN часть — нарезка маршрутов; все мимо — сбой; часть мимо после нарезки — предупреждение.
	bad, out, handled := g.checkRoutes(ctx)
	if handled {
		return
	}
	if bad == len(probeAddrs) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.vpnState == "foreign" || g.vpnState == "off" || g.mode == "off" {
			return
		}
		if out == "" {
			out = "не определён"
		}
		why := "трафик к пробе идёт не через наш TUN (выход: " + out + ")"
		if g.lastForeign != "" {
			why = "чужой VPN " + g.lastForeign + " перехватывает маршруты (выход: " + out + ")"
		}
		g.failLocked(ctx, why)
		return
	}
	if bad > 0 {
		g.setBypass(out)
	}
	// Сначала ждём, пока urltest проверит мосты (ответ Clash API на проверку группы — событие готовности), до vpnBridgeWait;
	// без этого проба туннеля объявляла провал раньше, чем мосты успевали ответить.
	if why := g.waitBridges(ctx); why != "" {
		if g.serverReachable(ctx) {
			why = g.noteExitDead("мосты принимают соединения, проверка через них не прошла")
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.failLocked(ctx, why)
		return
	}
	var ok bool
	var err error
	for try := 0; try < 3; try++ {
		// порт входа проб читается в момент запроса у ЖИВОГО процесса; перезапуск VPN во время пробы (порты переназначаются) — не провал, а повтор
		if !g.waitVPNReady(ctx) {
			break
		}
		gen, addr := g.vpnGen()
		ok, err = g.probeOnce(ctx)
		if ok || ctx.Err() != nil {
			break
		}
		g2, a2 := g.vpnGen()
		if g2 == gen && a2 == addr {
			break // процесс тот же — провал настоящий
		}
		g.event("vpn.probe-restart", "was", addr, "now", a2)
	}
	exitDead := !ok && g.serverReachable(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if ok {
		g.fails = 0
		g.exclReset(false)
		g.setDNSDirectLocked(ctx, false)
		g.event("vpn.probe-ok")
		g.bridgesReady.Store(true)
		go g.checkExit(ctx, "up")
		return
	}
	why := "проверка туннеля не прошла"
	if err != nil {
		why += ": " + sanitize(err.Error())
	}
	if exitDead {
		// мосты живы, не работает выход: исключать мосты бессмысленно (все дадут то же)
		g.failLocked(ctx, g.noteExitDead(sanitize(why)))
		return
	}
	if g.excludeBridgeLocked(ctx, why) {
		go g.probe(ctx)
		return
	}
	g.failLocked(ctx, why)
}

// probeProxy — локальный вход проверок VPN sing-box (mixed 127.0.0.1:port → vpn-out); nil — VPN не запущен или входа нет.
// Процесс программы в vpnDirectProcs и по TUN идёт мимо туннеля, поэтому проба и адрес выхода меряются только через этот вход.
func (g *tunGuard) probeProxy() *url.URL {
	vsb := g.c.getVpnSb()
	if isNil(vsb) || !vsb.Effective().VPN {
		return nil
	}
	a := vsb.ChanAddr()
	if a == "" || strings.HasSuffix(a, ":0") {
		return nil
	}
	return &url.URL{Scheme: "http", Host: a}
}

// vpnGen — поколение процесса VPN (канал готовности меняется при каждой остановке) и адрес входа проб.
func (g *tunGuard) vpnGen() (<-chan struct{}, string) {
	vsb := g.c.getVpnSb()
	if isNil(vsb) {
		return nil, ""
	}
	return vsb.Ready(), vsb.ChanAddr()
}

// waitVPNReady — дождаться готовности процесса VPN (событие закрытия Ready), не дольше vpnBridgeWait. Без VPN — сразу true.
func (g *tunGuard) waitVPNReady(ctx context.Context) bool {
	rdy, _ := g.vpnGen()
	if rdy == nil {
		return true
	}
	// timer-ok: A дедлайн замера мостов
	t := time.NewTimer(vpnBridgeWait)
	defer t.Stop()
	select {
	case <-rdy:
		return true
	case <-ctx.Done():
	case <-t.C:
	}
	return false
}

// probeOnce — один HTTP-запрос пробы через текущий вход vpn-probe.
func (g *tunGuard) probeOnce(ctx context.Context) (bool, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, singbox.VPNProbeURL, nil)
	resp, err := g.probeClient().Do(req)
	ok := err == nil && resp.StatusCode == http.StatusNoContent
	if resp != nil {
		resp.Body.Close()
	}
	return ok, err
}

// probeClient — HTTP-клиент пробы туннеля: через вход vpn-probe, без него — обычный (проверки без запущенного VPN).
func (g *tunGuard) probeClient() *http.Client {
	if u := g.probeProxy(); u != nil {
		return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
	}
	return http.DefaultClient
}

// vpnBridgeWait — сколько ждать первого успешного замера мостов urltest после подъёма VPN.
var vpnBridgeWait = 10 * time.Second

// vpnGroupWait — сколько ждать замера всей группы; дальше мосты меряются по одному и работа начинается по первому ответившему
// (мёртвый мост не задерживает остальные: замер группы заканчивается только когда ответили/провалились все).
var vpnGroupWait = 3 * time.Second

// waitBridges — проверка мостов группы vpn-out через Clash API (GET /group/vpn-out/delay отвечает, когда замер закончен).
// "" — хотя бы один мост ответил (или проверить нельзя — тогда решает HTTP-проба); иначе причина сбоя.
func (g *tunGuard) waitBridges(ctx context.Context) string {
	vsb := g.c.getVpnSb()
	if isNil(vsb) {
		return ""
	}
	wctx, cancel := context.WithTimeout(ctx, vpnBridgeWait)
	defer cancel()
	var res map[string]int
	u := "/group/vpn-out/delay?url=" + url.QueryEscape(singbox.VPNProbeURL) + "&timeout=" + strconv.Itoa(int(vpnBridgeWait/time.Millisecond)-1000)
	gw := min(vpnGroupWait, vpnBridgeWait/2)
	gctx, gcancel := context.WithTimeout(wctx, gw)
	err := vsb.Clash(gctx, "GET", u, nil, &res)
	groupLate := gctx.Err() != nil
	gcancel()
	if err != nil && wctx.Err() == nil && groupLate {
		// группа не успела за gw: не ждём всех, меряем мосты по одному — первый ответивший достаточно
		return g.raceMembers(wctx, vsb)
	}
	if err != nil {
		if wctx.Err() != nil {
			return "ни один мост VPN не ответил за " + strconv.Itoa(int(vpnBridgeWait/time.Second)) + " с"
		}
		if strings.Contains(err.Error(), "clash-status") {
			return "ни один мост VPN не ответил (urltest)"
		}
		return "" // Clash недоступен — решает HTTP-проба
	}
	for _, d := range res {
		if d > 0 {
			return ""
		}
	}
	// Пустой ответ — не провал: если замер группы уже идёт (стартовый у urltest), sing-box отвечает пустой картой сразу, не дожидаясь.
	// Тогда меряем мосты по одному параллельно и ждём первого ответившего (событие, не опрос).
	return g.raceMembers(wctx, vsb)
}

// raceMembers — мосты группы vpn-out меряются по одному (/proxies/<мост>/delay) параллельно; "" — первый же ответивший.
func (g *tunGuard) raceMembers(ctx context.Context, vsb api.Singbox) string {
	to := "ни один мост VPN не ответил за " + strconv.Itoa(int(vpnBridgeWait/time.Second)) + " с"
	var grp struct {
		All []string `json:"all"`
	}
	if err := vsb.Clash(ctx, "GET", "/proxies/vpn-out", nil, &grp); err != nil || len(grp.All) == 0 {
		if ctx.Err() != nil {
			return to
		}
		return "ни один мост VPN не ответил"
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan bool, len(grp.All))
	q := "/delay?url=" + url.QueryEscape(singbox.VPNProbeURL) + "&timeout=" + strconv.Itoa(int(vpnBridgeWait/time.Millisecond)-1000)
	for _, m := range grp.All {
		go func(m string) {
			var r struct {
				Delay int `json:"delay"`
			}
			err := vsb.Clash(rctx, "GET", "/proxies/"+url.PathEscape(m)+q, nil, &r)
			done <- err == nil && r.Delay > 0
		}(m)
	}
	for range grp.All {
		select {
		case ok := <-done:
			if ok {
				return ""
			}
		case <-ctx.Done():
			return to
		}
	}
	return "ни один мост VPN не ответил"
}

// failLocked — шаг лестницы fail-open. Под mu.
func (g *tunGuard) failLocked(ctx context.Context, why string) {
	g.bridgesReady.Store(false)
	if g.lastForeign != "" && g.mode != "off" {
		// Поверх чужого VPN неудача пробы — сразу fail-open (даже с галочкой): не держим сеть ПК перекрытой, канал не страдает.
		g.failOpenLocked(ctx, why)
		return
	}
	if g.lock() {
		// С галочкой не отпускаем: процесс VPN остаётся, интернет перекрыт до восстановления (событиями) или до выключения владельцем.
		g.blockLocked(ctx, "Интернет перекрыт: "+why, true)
		return
	}
	g.fails++
	g.vpnWhy = why
	switch {
	case g.fails == 1:
		g.vpnState = "error"
		g.setDNSDirectLocked(ctx, true) // пока проверка повторяется — имена не ждут мёртвые мосты
		g.event("vpn.fail", "n", 1, "why", why)
		// повтор проверки — только по событию: reconcile (смена сети, tun-crash, команда /vpn) сам запускает probe
	case g.fails == 2:
		g.vpnState = "failopen"
		g.event("vpn.failopen", "why", why)
		g.dropVPN(ctx)
	default:
		g.vpnState, g.mode = "off", "off"
		g.event("vpn.off", "why", why)
		g.dropVPN(ctx)
		if g.vpnWasUp { // сбой при старте/handover (адаптер ещё держит прежнее ядро) не повод стирать режим в конфиге
			g.c.persistWG.Add(1)
			go func() { defer g.c.persistWG.Done(); _ = g.c.persistVPNMode("off", false) }() // выключение переживает перезапуск (вне mu: замок записи)
		}
	}
}

// failOpenLocked — немедленный fail-open: снять перекрытие и якорь, остановить процесс VPN. Под mu.
func (g *tunGuard) failOpenLocked(ctx context.Context, why string) {
	g.exclReset(true)
	g.fails = 0
	g.vpnState, g.vpnWhy = "failopen", why
	g.blocked.Store(false)
	if g.lastForeign != "" {
		g.event("vpn.failopen", "why", why, "foreign", g.lastForeign)
	} else {
		g.event("vpn.failopen", "why", why)
	}
	g.releasePF(ctx, "failopen")
	g.dropVPN(ctx)
}

// blockLocked — состояние «перекрыт» (галочка vpn.lockExit). Процесс VPN не останавливаем; если он жив — один раз перерисовываем
// конфиг с отклонением всего, кроме исключений (приватные сети, канал/Лаборатория, свой процесс программы через vpn-out). Под mu.
// Выход из состояния — события (net-changed, foreign-changed, vpn-cmd, кнопка «Проверить»): пробы и проверка выхода; таймеров нет.
func (g *tunGuard) blockLocked(ctx context.Context, why string, rerender bool) {
	g.vpnState, g.vpnWhy = "blocked", why
	was := g.blocked.Swap(true)
	vsb := g.c.getVpnSb()
	if rerender && !was && !isNil(vsb) && vsb.Effective().VPN {
		if err := g.restartVPN(ctx); err != nil {
			g.vpnWhy = "защита не действует: процесс VPN не запускается (" + sanitize(err.Error()) + ")"
		}
	}
	g.event("vpn.blocked", "why", g.vpnWhy)
}

// exitVerdictLocked — с галочкой: итог проверки выхода переключает перекрытие. Под mu. Выход не определён/не наш → перекрыть;
// наш (или ожидаемый адрес не задан и проба туннеля прошла) → снять перекрытие. Выключенный VPN не трогаем.
func (g *tunGuard) exitVerdictLocked(ctx context.Context, res exitResult) {
	if !g.lock() || g.mode == "off" || (g.vpnState != "up" && g.vpnState != "blocked") {
		return
	}
	vsb := g.c.getVpnSb()
	if isNil(vsb) || !vsb.Effective().VPN {
		return
	}
	if res.Err == "" && (!res.Known || res.OK) {
		if !g.blocked.Load() {
			return
		}
		g.blocked.Store(false)
		g.vpnState, g.vpnWhy = "up", ""
		if err := g.restartVPN(ctx); err != nil {
			g.blockLocked(ctx, "защита не действует: процесс VPN не запускается ("+sanitize(err.Error())+")", false)
			return
		}
		g.event("vpn.unblocked", "ip", res.IP)
		return
	}
	why := "не удалось проверить выход (" + res.Err + ")"
	if res.Err == "" {
		why = "выход не через " + strings.Join(res.Expected, ", ") + ", сейчас через " + res.IP
		if res.Via != "" {
			why += " (" + res.Via + ")"
		}
	}
	g.blockLocked(ctx, "Интернет перекрыт: "+why, true)
}

// dropVPN — остановка процесса VPN (канал и ЛВС не трогаем). Горутина: под mu Apply не вызываем повторно.
func (g *tunGuard) dropVPN(ctx context.Context) {
	g.dnsDirect.Store(false)
	vsb := g.c.getVpnSb()
	if isNil(vsb) {
		return
	}
	go func() {
		actx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		if err := vsb.Apply(actx, api.Effective{}); err != nil {
			g.c.log.Error("vpn.drop-failed", "err", err.Error())
		}
	}()
}

// onTunCrash — sing-box с TUN упал (само-откат без TUN уже сделан в singbox). Считается неудачей; ЛВС до смены сети выключена.
func (g *tunGuard) onTunCrash(ctx context.Context, e api.Effective) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.c.log.Error("tun.crashed", "vpn", e.VPN, "lan", e.LAN)
	if e.LAN {
		g.lanOff, g.lanState, g.lanWhy = true, "error", "sing-box с TUN упал; повтор при смене сети"
		g.armAdapterRetry(ctx, "lan") // адаптер убитого процесса мог ещё не исчезнуть: повтор по его исчезновению
	}
	if e.VPN && g.lock() && g.mode != "off" {
		// С галочкой не открываем сеть: перекрыть и перезапустить VPN событием падения (reconcile поднимет процесс заново).
		g.blocked.Store(true)
		g.vpnState, g.vpnWhy = "blocked", "Интернет перекрыт: sing-box с TUN упал, перезапускаю"
		g.event("vpn.crash-blocked")
		go g.reconcile(ctx, "tun-crash")
		return
	}
	if e.VPN {
		g.fails++
		g.vpnWhy = "sing-box с TUN упал"
		g.armAdapterRetry(ctx, "vpn")
		switch {
		case g.fails >= 3:
			g.vpnState, g.mode = "off", "off"
			g.event("vpn.off", "why", g.vpnWhy)
			if g.vpnWasUp {
				g.c.persistWG.Add(1)
				go func() { defer g.c.persistWG.Done(); _ = g.c.persistVPNMode("off", false) }() // выключение переживает перезапуск
			}
		default:
			g.vpnState = "failopen"
			g.event("vpn.failopen", "why", g.vpnWhy)
		}
		return
	}
	g.event("lan.crashed")
}

// setMode — команда /vpn (в конфиг не пишется): сброс счётчика и пересчёт.
func (g *tunGuard) setMode(ctx context.Context, mode string) {
	if mode == "off" {
		g.releasePF(ctx, "vpn-cmd-off") // первым делом и без mu: выключение не ждёт зависшую операцию
	}
	g.mu.Lock()
	g.mode, g.fails, g.vpnState, g.vpnWhy = mode, 0, "off", ""
	if mode == "off" {
		g.blocked.Store(false)
	}
	g.mu.Unlock()
	g.reconcile(ctx, "vpn-cmd")
}

func (c *core) startTunGuard(ctx context.Context) {
	if c.cfg == nil || !c.f.Mode.AllowsTun() {
		return
	}
	g := c.tun
	if g == nil || (isNil(c.getSb()) && isNil(c.getVpnSb())) {
		return
	}
	go g.reconcile(ctx, "start") // по конфигу; по умолчанию (vpn off, lan пуст) ничего не включается
}

// Виды баннера/уведомления о сбое сервера.
const (
	BannerBlocked = "blocked" // галочка «только наш адрес» + сервер недоступен: интернет перекрыт
	BannerDirect  = "direct"  // без галочки: fail-open, интернет идёт напрямую
)

// vpnBannerKind — какой баннер показывать по состоянию сторожа ("" — никакого; VPN выключен/работает/чужой VPN/ошибка — без баннера).
func vpnBannerKind(mode, state string, lock bool) string {
	if mode == "off" {
		return ""
	}
	switch {
	case state == "blocked" && lock:
		return BannerBlocked
	case state == "failopen":
		return BannerDirect
	}
	return ""
}

// VPNBannerText — текст баннера и всплывающего сообщения.
func VPNBannerText(kind string) string {
	switch kind {
	case BannerBlocked:
		return "Включено «только через наш адрес», сервер недоступен — интернет перекрыт"
	case BannerExitDeadBlocked:
		return "Сервер доступен, но выход 104 не работает — интернет перекрыт («только через наш адрес»)"
	case BannerExitDeadDirect:
		return "Сервер доступен, но выход 104 не работает — интернет идёт напрямую, не через наш адрес"
	case BannerDirect:
		return "Сервер недоступен — интернет идёт напрямую, не через наш адрес"
	}
	return ""
}

// VPNNotice — одноразовые уведомления по переходам баннера: Update(kind) вернёт текст только при смене вида на непустой
// (повторы того же вида и возврат в "" молчат; после "" тот же вид снова даст уведомление).
type VPNNotice struct {
	mu   sync.Mutex
	last string
}

func (n *VPNNotice) Update(kind string) (text string, fire bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if kind == n.last {
		return "", false
	}
	n.last = kind
	if kind == "" {
		return "", false
	}
	return VPNBannerText(kind), true
}

// bridgeComplaint — событие «жалоба на мост»: ошибка исходящего соединения в выводе sing-box VPN (мост умер посреди работы
// без смены сети). Замер группы vpn-out через Clash API (/group/vpn-out/delay: заодно обновляет выбор urltest); провал
// всех мостов — проверка выхода. Пачка жалоб, пришедших во время замера, даёт один замер. Не блокирует.
func (g *tunGuard) bridgeComplaint(ctx context.Context) {
	if !g.bridgeBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer g.bridgeBusy.Store(false)
		g.mu.Lock()
		on := g.mode != "off" && g.vpnState != "off" && g.vpnState != "foreign" && !isNil(g.c.getVpnSb())
		g.mu.Unlock()
		if !on {
			return
		}
		why := g.waitBridges(ctx)
		g.event("vpn.bridge-complaint", "dead", why != "")
		if why != "" {
			g.checkExit(ctx, "bridge-complaint")
		}
	}()
}

// cleanDeadTun — убрать мёртвые адаптеры wintun, оставшиеся от убитых sing-box (только свои; по событию: старт TUN, ошибка открытия).
func (g *tunGuard) cleanDeadTunOnce(ctx context.Context) {
	g.cleanOnce.Do(func() { go g.cleanDeadTun(ctx, "first-start") })
}

func (g *tunGuard) cleanDeadTun(ctx context.Context, why string) {
	g.cleanMu.Lock()
	defer g.cleanMu.Unlock()
	fn := g.cleanFn
	if fn == nil {
		fn = cleanup.RemoveDeadTunDevices
	}
	rep, err := fn(ctx, []string{g.adapter("vpn"), g.adapter("lan")})
	if err != nil {
		g.c.log.Error("tun.dead-clean", "why", why, "err", err.Error())
		return
	}
	if len(rep.Found) > 0 {
		g.c.log.Info("tun.dead-clean", "why", why, "removed", strings.Join(rep.Removed, "; "), "unremoved", strings.Join(rep.Unremoved, "; "))
	}
}

// handoverBeforeVPN — перед своим переключением VPN (вкл/выкл) переводит сессию канала с пути через локальный sing-box
// (ws-sslip: смена маршрута по умолчанию рвёт его соединения) на путь, который ядро дозванивает само. Не вышло — VPN применяется как раньше.
func (g *tunGuard) handoverBeforeVPN(ctx context.Context) {
	h, ok := g.c.getCh().(interface {
		HandoverDirect(context.Context) api.HandoverResult
	})
	if !ok {
		return
	}
	r := h.HandoverDirect(ctx)
	switch {
	case !r.Need:
	case r.Skip:
		g.c.log.Info("vpn-handover-skip", "reason", r.Why)
	default:
		g.c.log.Info("vpn-handover", "from", r.From, "to", r.To, "ok", r.OK)
	}
}
