package core

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"sync"

	"remoteagents/internal/api"
	"remoteagents/internal/forward"
	"remoteagents/internal/lanprobe"
	"remoteagents/internal/platform"
)

// lanProber — для каждой уступленной чужому адаптеру части подсети ЛВС проверяет, что за адаптером та же сеть клиники
// (SSH-ключ testHost из конфига). Проба — в отдельной горутине, не чаще одной за раз; запускается событиями (lanWatch.check).
type lanProber struct {
	cfg    func() *api.Config
	log    api.Logger
	probe  func(ctx context.Context, l api.LANCfg, iface string) string // подменяется в тестах
	notify func()                                                       // статус/тревоги изменились

	mu      sync.Mutex
	res     map[string]lanForeign // prefix -> итог
	running bool
	pending []forward.Ceded
	has     bool
}

// lanForeign — итог пробы одной уступленной части (для страницы/трея).
type lanForeign struct {
	Prefix string `json:"prefix"`
	Iface  string `json:"iface"`
	Result string `json:"result"`
	Level  string `json:"level"` // "" (инфо) | warn
	Text   string `json:"text"`
}

// lanForeignText — текст и уровень статуса по исходу пробы.
func lanForeignText(prefix, iface, result string) (text, level string) {
	switch result {
	case lanprobe.Same:
		return "ЛВС клиники идёт через ваш " + iface, ""
	case lanprobe.Other:
		return "Подсеть " + prefix + " занята другой сетью на ПК — клиника доступна по именам", AlertWarn
	case lanprobe.NoAnswer:
		return iface + " забрал сеть клиники, но не пропускает к ней", AlertWarn
	}
	return "Подсеть " + prefix + " занята на ПК (" + iface + "), проверить нельзя — нет отпечатка в конфиге", ""
}

// lanForPrefix — запись ЛВС, подсеть которой пересекается с уступленной частью.
func lanForPrefix(cfg *api.Config, p netip.Prefix) (api.LANCfg, bool) {
	if cfg == nil {
		return api.LANCfg{}, false
	}
	for _, l := range cfg.LAN {
		if !l.Share.Enabled {
			continue
		}
		for _, s := range l.Share.Subnets {
			sp, err := netip.ParsePrefix(s)
			if err != nil {
				a, e2 := netip.ParseAddr(s)
				if e2 != nil {
					continue
				}
				sp = netip.PrefixFrom(a, a.BitLen())
			}
			if sp.Overlaps(p) {
				return l, true
			}
		}
	}
	return api.LANCfg{}, false
}

// realLANProbe — настоящая проба: адаптер выбирается по имени из чужого маршрута (наш TUN отвергается).
func realLANProbe(ctx context.Context, l api.LANCfg, iface string) string {
	if l.TestHost == "" || len(l.TestHostKeys) == 0 {
		return lanprobe.Unknown
	}
	f, src, err := lanprobe.PickAdapter(iface, lanprobe.ListIfaces(), platform.IsOwnIface)
	if err != nil {
		return lanprobe.NoAnswer
	}
	port := l.TestPort
	if port == 0 {
		port = 22
	}
	return lanprobe.Probe(ctx, lanprobe.Params{Host: l.TestHost, Port: port, Keys: l.TestHostKeys, Iface: f, Src: src})
}

// update — актуальный список уступленных частей: убрать ушедшие, проверить остальные (после каждого пересчёта ЛВС).
func (p *lanProber) update(ctx context.Context, ceded []forward.Ceded) {
	p.mu.Lock()
	p.pending, p.has = ceded, true
	if p.running {
		p.mu.Unlock()
		return
	}
	p.running = true
	p.mu.Unlock()
	go p.loop(ctx)
}

func (p *lanProber) loop(ctx context.Context) {
	for {
		p.mu.Lock()
		if !p.has || ctx.Err() != nil {
			p.running = false
			p.mu.Unlock()
			return
		}
		ceded := p.pending
		p.has = false
		p.mu.Unlock()
		p.run(ctx, ceded)
	}
}

func (p *lanProber) run(ctx context.Context, ceded []forward.Ceded) {
	cfg := p.cfg()
	next := map[string]lanForeign{}
	for _, c := range ceded {
		if ctx.Err() != nil {
			return
		}
		key := c.Prefix.String()
		l, ok := lanForPrefix(cfg, c.Prefix)
		var r string
		if ok {
			r = p.probe(ctx, l, c.Iface)
		} else {
			r = lanprobe.Unknown
		}
		t, lv := lanForeignText(key, c.Iface, r)
		next[key] = lanForeign{Prefix: key, Iface: c.Iface, Result: r, Level: lv, Text: t}
	}
	p.mu.Lock()
	old := p.res
	p.res = next
	p.mu.Unlock()
	changed := len(old) != len(next)
	for k, v := range next {
		if o, ok := old[k]; !ok || o != v {
			changed = true
			p.log.Info("lan-probe", "prefix", v.Prefix, "iface", v.Iface, "result", v.Result)
		}
	}
	if changed {
		p.notify()
	}
}

// status — список для страницы, по префиксу.
func (p *lanProber) status() []lanForeign {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]lanForeign, 0, len(p.res))
	for _, v := range p.res {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Prefix < out[j].Prefix })
	return out
}

// lanFakeDomains — домены ЛВС, которым нужен fake-IP: у записи ЛВС есть уступлённая часть с исходом other/noanswer/unknown
// (исход same — настоящие адреса). Отсортированы, без повторов.
func (c *core) lanFakeDomains() []string {
	lp := c.lanProbe
	if lp == nil || c.cfg == nil {
		return nil
	}
	return fakeDomains(c.cfg, lp.status())
}

func fakeDomains(cfg *api.Config, st []lanForeign) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range st {
		if v.Result == lanprobe.Same {
			continue
		}
		p, err := netip.ParsePrefix(v.Prefix)
		if err != nil {
			continue
		}
		if l, ok := lanForPrefix(cfg, p); ok {
			for _, d := range l.Share.Domains {
				if d = strings.ToLower(strings.TrimSpace(d)); d != "" && !seen[d] {
					seen[d] = true
					out = append(out, d)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// lanProbeChanged — итоги проб изменились: тревоги (other/noanswer) по частям, затем статус страницы.
func (c *core) lanProbeChanged() {
	want := map[string]lanForeign{}
	for _, v := range c.lanProbe.status() {
		if v.Level == AlertWarn {
			want["lan-foreign-"+v.Prefix] = v
		}
	}
	for _, a := range c.alerts.List() {
		if _, ok := want[a.ID]; !ok && strings.HasPrefix(a.ID, "lan-foreign-") {
			c.alertClear(a.ID)
		}
	}
	for id, v := range want {
		c.alertSet(id, AlertWarn, v.Text)
	}
	c.publishStatus()
	// набор fake-доменов сменился → один пересбор ЛВС через общий reconcile (он сравнит lanWant и перезапустит только при изменении)
	key := strings.Join(c.lanFakeDomains(), ",")
	c.lanFakeMu.Lock()
	chg := key != c.lanFakeKey
	c.lanFakeKey = key
	ctx := c.lanCtx
	c.lanFakeMu.Unlock()
	if chg && ctx != nil && c.tun != nil {
		c.tun.reconcile(ctx, "lan-fake")
	}
}
