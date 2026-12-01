package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"remoteagents/internal/api"
)

// exitResult — итог проверки внешнего адреса выхода. OK — ip входит в ожидаемые адреса (Expected); при пустом Expected OK не определён (Known=false).
type exitResult struct {
	IP       string   `json:"ip"`
	Via      string   `json:"via"`
	OK       bool     `json:"ok"`
	Known    bool     `json:"known"` // есть с чем сравнивать (vpn.exitIPs или IP узлов)
	Expected []string `json:"expected"`
	Err      string   `json:"error,omitempty"`
	At       string   `json:"at"`
	Reason   string   `json:"reason,omitempty"` // событие, вызвавшее проверку
}

// Запрос выхода идёт через мост (TLS до внешнего сервера через vpn-out): 5 с мало, когда путь через дальний узел только прогрелся.
var (
	exitDialTimeout = 5 * time.Second
	exitReqTimeout  = 12 * time.Second
)

var exitURLs = []string{"https://api.ipify.org", "https://ifconfig.me/ip", "https://www.cloudflare.com/cdn-cgi/trace"}

// expectedExitIPs — vpn.exitIPs; пусто → IP узлов vpn.nodes (поле server, если это IP-адрес).
func expectedExitIPs(cfg *api.Config) []string {
	if cfg == nil {
		return nil
	}
	if len(cfg.VPN.ExitIPs) > 0 {
		return cfg.VPN.ExitIPs
	}
	var out []string
	for _, raw := range cfg.VPN.Nodes {
		var o struct {
			Server string `json:"server"`
		}
		if json.Unmarshal(raw, &o) == nil {
			if ip, err := netip.ParseAddr(o.Server); err == nil {
				out = append(out, ip.String())
			}
		}
	}
	return out
}

// parseExitIP — тело ответа: просто IP либо cloudflare trace (строка ip=...).
func parseExitIP(body string) string {
	body = strings.TrimSpace(body)
	if ip, err := netip.ParseAddr(body); err == nil {
		return ip.String()
	}
	for _, ln := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(ln), "ip="); ok {
			if ip, err := netip.ParseAddr(v); err == nil {
				return ip.String()
			}
		}
	}
	return ""
}

// fetchExitIP — внешний адрес без системного прокси; первый успешный из exitURLs. remote — адрес сервера проверки (для определения интерфейса выхода).
func fetchExitIP(ctx context.Context) (ip, remote string, err error) {
	return fetchExitIPVia(ctx, nil)
}

// fetchExitIPVia — то же через прокси proxy (nil — без прокси). remote — адрес, к которому подключился клиент (при прокси это сам прокси).
func fetchExitIPVia(ctx context.Context, proxy *url.URL) (ip, remote string, err error) {
	var last error = errors.New("нет адресов проверки")
	for _, u := range exitURLs {
		var rem string
		d := &net.Dialer{Timeout: exitDialTimeout}
		tr := &http.Transport{Proxy: proxyFn(proxy), DisableKeepAlives: true,
			DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
				cn, err := d.DialContext(ctx, n, a)
				if err == nil {
					rem = cn.RemoteAddr().String()
				}
				return cn, err
			}}
		cctx, cancel := context.WithTimeout(ctx, exitReqTimeout)
		req, _ := http.NewRequestWithContext(cctx, http.MethodGet, u, nil)
		resp, e := (&http.Client{Transport: tr}).Do(req)
		if e == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if p := parseExitIP(string(b)); resp.StatusCode == 200 && p != "" {
				cancel()
				tr.CloseIdleConnections()
				return p, rem, nil
			}
			e = errors.New(u + ": неожиданный ответ")
		}
		cancel()
		tr.CloseIdleConnections()
		last = e
	}
	return "", "", last
}

func proxyFn(u *url.URL) func(*http.Request) (*url.URL, error) {
	if u == nil {
		return nil
	}
	return http.ProxyURL(u)
}

// recheckExitDead — событие «выход мог ожить» (снят отказ, канал up): если стоит отказ «выход 104 мёртв», перепроверить выход.
// Успешная проверка снимает exitDead и тревогу exit104-dead (статус vpn публикуется без cause). Без опроса.
func (g *tunGuard) recheckExitDead(ctx context.Context, why string) {
	if g == nil || !g.exitDead.Load() {
		return
	}
	g.c.log.Info("vpn.exit-recheck", "why", why)
	go g.checkExit(ctx, "button") // "button": проверка допустима и до готовности мостов
}

// checkExit — одна проверка выхода (по событию). Если уже идёт — не запускает вторую. Результат кладётся в снимок статуса VPN.
func (g *tunGuard) checkExit(ctx context.Context, reason string) {
	// Проверка выхода по событию «мост выбран» (проба туннеля прошла → "up"). Прочие события до готовности мостов не проверяют:
	// запрос через ещё не размеченный vpn-out даёт ложное «выход не работает», а занятый флаг глушил бы настоящую проверку.
	if reason != "up" && reason != "button" && !g.bridgesReady.Load() {
		return
	}
	if !g.exitBusy.CompareAndSwap(false, true) {
		g.exitPending.Store(reason) // идёт другая проверка — по её окончании выполнится ещё одна (событие не теряется)
		return
	}
	defer func() {
		g.exitBusy.Store(false)
		if r, _ := g.exitPending.Swap("").(string); r != "" && ctx.Err() == nil {
			go g.checkExit(ctx, r)
		}
	}()
	c := g.c
	res := exitResult{Expected: expectedExitIPs(c.cfg), At: time.Now().Format(time.RFC3339), Reason: reason}
	res.Known = len(res.Expected) > 0
	px := g.probeProxy()  // адрес выхода — через vpn-out нашего VPN, а не напрямую из процесса программы (он мимо туннеля)
	gen0, _ := g.vpnGen() // поколение процесса VPN на момент взятия адреса прокси
	ip, rem, err := fetchExitFault(ctx, px)
	if err != nil && px != nil && ctx.Err() == nil {
		// Первый запрос после подъёма мог попасть на ещё прогревающийся мост: один повтор сразу (по событию «ответа нет», не по таймеру)
		// при том же процессе VPN; адрес входа перечитывается — перезапуск VPN поменял бы порт.
		if px2 := g.probeProxy(); px2 != nil {
			px = px2
			gen0, _ = g.vpnGen()
			ip, rem, err = fetchExitFault(ctx, px)
		}
	}
	if err != nil {
		if gen1, _ := g.vpnGen(); gen1 != gen0 {
			// Процесс VPN перезапущен за время проверки: ошибка относится к прежнему экземпляру (старый порт прокси) — результат устарел.
			// Проверка нового экземпляра придёт по событию «up».
			g.c.log.Info("vpn.exit-stale", "reason", reason, "err", sanitize(err.Error()))
			return
		}
	}
	if err != nil {
		res.Err = sanitize(err.Error())
	} else {
		res.IP = ip
		if px != nil {
			res.Via = "vpn-out"
		} else if h, _, e := net.SplitHostPort(rem); e == nil {
			res.Via = c.plat.ExitIface(net.JoinHostPort(h, "443"))
		}
		for _, x := range res.Expected {
			if x == ip {
				res.OK = true
			}
		}
	}
	g.exit.Store(res)
	if res.OK {
		g.exclReset(false)
		g.exitDead.Store(false)
		g.mu.Lock()
		g.setDNSDirectLocked(ctx, false)
		g.mu.Unlock()
	}
	// Адрес выхода не получен, а сервер отвечает — отказ (б): выход 104 не работает; мосты не исключаем.
	exitDead := res.Err != "" && g.serverReachable(ctx)
	if exitDead {
		res.Err = g.noteExitDead(res.Err)
		g.exit.Store(res)
	}
	g.mu.Lock()
	if !exitDead && (res.Err != "" || (res.Known && !res.OK)) {
		why := "выход не наш"
		if res.Err != "" {
			why = "выход не проверен"
		}
		if g.excludeBridgeLocked(ctx, why+" ("+res.IP+")") {
			g.mu.Unlock()
			go g.probe(ctx) // после перезапуска — проба туннеля и новая проверка выхода
			return
		}
	}
	g.event("vpn.exit", "ip", res.IP, "via", res.Via, "ok", res.OK, "known", res.Known, "reason", reason)
	g.exitVerdictLocked(ctx, res)
	g.mu.Unlock()
	if g.exitConfirmed(res) {
		c.confirmLiveTrial() // выход подтверждён — пробное окно изменения vpn закрывается
	}
}

// CheckExit — кнопка «Проверить»: проверка выхода сейчас, возвращает итог.
func (c *core) CheckExit(ctx context.Context) (map[string]any, error) {
	if c.tun == nil {
		return nil, api.ErrNotSupported
	}
	c.tun.checkExit(ctx, "button")
	c.checkSysProxy(ctx, "button")
	return c.tun.status(), nil
}

// exitConfirmed — выход подтверждён только когда наш VPN реально поднят и состояние «up»: адрес из ожидаемых;
// если ожидаемые не заданы — трафик пробы идёт через наш TUN (проба туннеля прошла). Чужой выход/неподнятый VPN не подтверждает.
func (g *tunGuard) exitConfirmed(res exitResult) bool {
	if res.Err != "" {
		return false
	}
	vsb := g.c.getVpnSb()
	g.mu.Lock()
	st, mode := g.vpnState, g.mode
	g.mu.Unlock()
	if isNil(vsb) || !vsb.Effective().VPN || mode == "off" || st != "up" {
		return false
	}
	if res.Known {
		return res.OK
	}
	_, ok := g.tunExitOK()
	return ok
}

// fetchExitFault — fetchExitIPVia с имитацией «выход 104 мёртв» (debug fault exit104): адрес не получен, сервер при этом доступен.
func fetchExitFault(ctx context.Context, px *url.URL) (string, string, error) {
	if faultExit104.Load() {
		return "", "", errors.New("fault-injected: выход 104")
	}
	return fetchExitIPVia(ctx, px)
}
