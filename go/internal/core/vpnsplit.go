package core

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/platform"
	"remoteagents/internal/singbox"
)

// Этап 1b: защита от более мелких маршрутов чужого VPN. Наши маршруты 0/1+128/1 проигрывают чужим /2…/8 и мельче:
// проверяем, что 14 адресов (по одному из каждой /4, кроме 224/4 и 240/4 — они не публичные) выходят через наш TUN;
// если нет — читаем таблицу маршрутов, нарезаем route_address блоками /min(L+1, MaxVPNSplit) и перезапускаем VPN один раз.
// Только события: проверка идёт после включения и на net-changed/foreign-changed (через probe), таймеров нет.

// probeAddrs — по одному публичному адресу из каждой /4 (вне vpnExclude).
var probeAddrs = []string{
	"8.8.8.8:53", "20.20.20.20:53", "34.34.34.34:53", "52.52.52.52:53", "74.125.0.1:53", "88.88.88.88:53",
	"104.16.0.1:53", "120.120.120.120:53", "130.130.130.130:53", "151.101.1.1:53", "170.170.170.170:53",
	"185.185.185.185:53", "199.199.199.199:53", "208.67.222.222:53",
}

// foreignRoutes — чтение таблицы маршрутов (подменяется в тестах): длина самого длинного чужого публичного префикса и адаптер.
var foreignRoutes = platform.ForeignRoutePrefix

// sweep — сколько проб ушло мимо нашего TUN и через какой адаптер (первый встреченный).
func (g *tunGuard) sweep() (bad int, via string) {
	ours := g.adapter("vpn")
	for _, a := range probeAddrs {
		out := g.c.plat.ExitIface(a)
		if out != "" && strings.EqualFold(out, ours) {
			continue
		}
		bad++
		if via == "" {
			via = out
		}
	}
	return bad, via
}

// checkRoutes — этап 1b: проверка проб, при необходимости нарезка и одно перезапуск VPN. Возвращает число плохих проб после
// всех мер и адаптер, куда они ушли; handled — состояние уже изменено (отказ перезапуска), probe дальше не идёт.
func (g *tunGuard) checkRoutes(ctx context.Context) (bad int, via string, handled bool) {
	bad, via = g.sweep()
	if bad == 0 {
		g.setBypass("")
		return 0, "", false
	}
	l, fvia := foreignRoutes()
	want := min(l+1, singbox.MaxVPNSplit)
	if l == 0 || int(g.split.Load()) >= want {
		return bad, g.pickVia(via, fvia, bad), false
	}
	g.mu.Lock()
	if g.vpnState == "foreign" || g.vpnState == "off" || g.mode == "off" {
		g.mu.Unlock()
		return bad, via, true
	}
	g.split.Store(int32(want))
	g.c.log.Info("vpn.split", "len", want, "foreign", fvia, "bad", bad)
	if err := g.restartVPN(ctx); err != nil {
		g.failLocked(ctx, "apply: "+sanitize(err.Error()))
		g.mu.Unlock()
		return bad, via, true
	}
	g.event("vpn.state", "vpn", g.vpnState, "split", want)
	g.mu.Unlock()
	bad, via = g.sweep()
	return bad, g.pickVia(via, fvia, bad), false
}

func (g *tunGuard) pickVia(via, fvia string, bad int) string {
	if bad == 0 {
		return ""
	}
	if via == "" {
		via = fvia
	}
	if via == "" {
		via = "не определён"
	}
	return via
}

// restartVPN — перерисовать конфиг VPN и перезапустить процесс (те же Effective). Под mu.
func (g *tunGuard) restartVPN(ctx context.Context) error {
	vsb := g.c.getVpnSb()
	if isNil(vsb) {
		return nil
	}
	defer g.c.underlay()
	actx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	err := vsb.Apply(actx, api.Effective{VPN: true})
	if errors.Is(err, singbox.ErrVPNRolledBack) {
		// Новый конфиг не запустился, прежний снова работает: VPN жив, причина — в журнал.
		g.c.log.Error("vpn.restart-rolled-back", "err", err.Error())
		return nil
	}
	return err
}

// resetSplit — чужих маршрутов нет, нарезка не нужна: вернуть 0/1 (перезапуск — отдельно, если VPN уже поднят). Под mu.
func (g *tunGuard) resetSplit(ctx context.Context) {
	if g.split.Load() == 0 {
		return
	}
	g.split.Store(0)
	g.bypass = ""
	vsb := g.c.getVpnSb()
	if !isNil(vsb) && vsb.Effective().VPN {
		g.c.log.Info("vpn.split", "len", 0)
		if err := g.restartVPN(ctx); err != nil {
			g.c.log.Error("vpn.split-reset-failed", "err", err.Error())
		}
	}
}

func (g *tunGuard) setBypass(via string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bypass == via {
		return
	}
	g.bypass = via
	g.event("vpn.bypass", "via", via)
}

func (g *tunGuard) excluded() []string {
	g.exclMu.Lock()
	defer g.exclMu.Unlock()
	out := make([]string, 0, len(g.excl))
	for k := range g.excl {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// exclReset — сброс счётчика попыток (выход подтверждён); all — и список исключённых.
func (g *tunGuard) exclReset(all bool) {
	g.exclMu.Lock()
	g.exclTries = 0
	if all {
		g.excl = nil
	}
	g.exclMu.Unlock()
}

// vpnOutNow — текущий выбранный мост группы vpn-out и число мостов (Clash API процесса VPN).
func (g *tunGuard) vpnOutNow(ctx context.Context) (string, int) {
	vsb := g.c.getVpnSb()
	if isNil(vsb) {
		return "", 0
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out struct {
		Now string   `json:"now"`
		All []string `json:"all"`
	}
	if err := vsb.Clash(cctx, "GET", "/proxies/vpn-out", nil, &out); err != nil {
		return "", 0
	}
	return out.Now, len(out.All)
}

// excludeBridgeLocked — по событию неверного выхода/провала пробы: текущий мост vpn-out исключается, VPN перерисовывается и
// перезапускается. Не больше числа мостов попыток подряд; true — перезапуск сделан (вызывающий запускает пробу заново), false —
// попытки исчерпаны/моста нет (прежнее поведение: перекрытие/fail-open). Под mu.
func (g *tunGuard) excludeBridgeLocked(ctx context.Context, why string) bool {
	if g.mode == "off" || (g.vpnState != "up" && g.vpnState != "blocked" && g.vpnState != "error") {
		return false
	}
	now, n := g.vpnOutNow(ctx)
	g.exclMu.Lock()
	if now == "" || g.exclTries >= n-1 || g.excl[now] {
		g.exclMu.Unlock()
		g.exclReset(true)
		return false
	}
	if g.excl == nil {
		g.excl = map[string]bool{}
	}
	g.excl[now] = true
	g.exclTries++
	tries := g.exclTries
	g.exclMu.Unlock()
	g.event("vpn.bridge-excluded", "bridge", now, "why", why, "try", tries, "of", n)
	if err := g.restartVPN(ctx); err != nil {
		g.c.log.Error("vpn.exclude-restart-failed", "err", err.Error())
		return false
	}
	return true
}

// geoipChanged — файл списка адресов обновлён: перерисовать конфиг и перезапустить только процесс VPN (канал и ЛВС не трогаем).
func (g *tunGuard) geoipChanged(ctx context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	vsb := g.c.getVpnSb()
	if isNil(vsb) || !vsb.Effective().VPN {
		return // VPN выключен: файл подхватит первый рендер
	}
	if err := g.restartVPN(ctx); err != nil {
		g.c.log.Error("vpn.geoip-restart-failed", "err", err.Error())
	}
}
