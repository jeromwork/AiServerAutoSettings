package core

import (
	"context"
	"encoding/json"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"remoteagents/internal/api"
)

// Два разных отказа VPN: (а) мосты/109 недоступны; (б) 109 доступен (мост принимает соединение), но выход 104 не работает
// (например, не оплачен прокси). В (б) мосты не виноваты — их не исключаем, причина в состоянии/журнале/уведомлении отдельная.

const exitDeadWhy = "сервер доступен, выход 104 не работает"

// Виды баннера для отказа (б): поведение как при сбое сервера (перекрытие с галочкой / напрямую без неё).
const (
	BannerExitDeadBlocked = "exit-dead-blocked"
	BannerExitDeadDirect  = "exit-dead-direct"
)

// dialServer — достижимость узла (TCP-соединение); подменяется в тестах.
var dialServer = func(ctx context.Context, addr string) bool {
	d := net.Dialer{Timeout: 3 * time.Second}
	cn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	cn.Close()
	return true
}

// nodeAddrs — "host:port" узлов vpn.nodes (по имени, без повторов).
func nodeAddrs(cfg *api.Config) []string {
	if cfg == nil {
		return nil
	}
	names := make([]string, 0, len(cfg.VPN.Nodes))
	for n := range cfg.VPN.Nodes {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		var o struct {
			Server string `json:"server"`
			Port   int    `json:"server_port"`
		}
		if json.Unmarshal(cfg.VPN.Nodes[n], &o) != nil || o.Server == "" {
			continue
		}
		if o.Port == 0 {
			o.Port = 443
		}
		a := net.JoinHostPort(o.Server, strconv.Itoa(o.Port))
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// serverReachable — жив ли наш сервер (109). Основной признак — состояние канала до него: есть канал и он up → жив
// (канал down → отказ типа (а)). TCP к узлам vpn.nodes — только когда канала нет совсем (узлы часто мосты/relay, их ответ
// о 109 ничего не говорит; UDP-узлы дали бы ложный отказ).
func (g *tunGuard) serverReachable(ctx context.Context) bool {
	if ch := g.c.getCh(); !isNil(ch) {
		return ch.State().State == "up"
	}
	return g.nodesReachable(ctx)
}

// nodesReachable — хотя бы один узел VPN принимает соединение (параллельно, первый успех, не дольше 3 с). Без узлов — false.
func (g *tunGuard) nodesReachable(ctx context.Context) bool {
	addrs := nodeAddrs(g.c.cfg)
	if len(addrs) == 0 {
		return false
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan bool, len(addrs))
	var wg sync.WaitGroup
	for _, a := range addrs {
		wg.Add(1)
		go func(a string) { defer wg.Done(); done <- dialServer(rctx, a) }(a)
	}
	for range addrs {
		if <-done {
			return true
		}
	}
	return false
}

// noteExitDead — отказ (б): отдельная причина в журнал ошибок и в состояние. Вызывать до failLocked/без mu.
func (g *tunGuard) noteExitDead(detail string) string {
	g.exitDead.Store(true)
	why := exitDeadWhy
	if detail != "" {
		why += " (" + detail + ")"
	}
	g.c.log.Error("vpn.exit-dead", "why", why)
	return why
}

// setDNSDirectLocked — запасной прямой DNS (только dnsViaServer без галочки): перерисовать конфиг, если значение изменилось. Под mu.
func (g *tunGuard) setDNSDirectLocked(ctx context.Context, on bool) {
	if g.dnsDirect.Swap(on) == on || g.c.cfg == nil || !g.c.cfg.VPN.DNSViaServer || g.lock() {
		return
	}
	vsb := g.c.getVpnSb()
	if isNil(vsb) || !vsb.Effective().VPN {
		return
	}
	g.event("vpn.dns-fallback", "on", on)
	if err := g.restartVPN(ctx); err != nil {
		g.c.log.Error("vpn.dns-fallback-restart-failed", "err", err.Error())
		g.failOpenLocked(ctx, "VPN не запускается: "+sanitize(err.Error())) // интернет ПК не должен оставаться отрезанным
	}
}
