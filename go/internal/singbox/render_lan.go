package singbox

import (
	"errors"
	"net"
	"net/netip"
	"sort"
	"strings"

	"remoteagents/internal/api"
	"remoteagents/internal/forward"
)

// LANSubnets — подсети клиники из lan[].share.subnets (включённые), без пересечения с адресами самого ПК
// (домашняя сеть не перехватывается, как в tun.py v2; пересечение режется по частям — forward.Decide).
// Второй результат — уступленные части.
func LANSubnets(cfg *api.Config, routes []forward.Route) (nets, skipped []string) {
	ours, ceded := LANDecide(cfg, routes)
	for _, p := range ours {
		nets = append(nets, p.String())
	}
	for _, c := range ceded {
		skipped = append(skipped, c.Prefix.String())
	}
	return nets, skipped
}

// LANDecide — подсети ЛВС из конфига против живых маршрутов ПК (чужие VPN/сети) и адресов самого ПК:
// ours — что берёт наш TUN, ceded — что уже ведёт чужой маршрут.
func LANDecide(cfg *api.Config, routes []forward.Route) (ours []netip.Prefix, ceded []forward.Ceded) {
	var local []netip.Prefix
	if as, err := net.InterfaceAddrs(); err == nil {
		for _, a := range as {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				local = append(local, p.Masked())
			}
		}
	}
	var subs []netip.Prefix
	for _, l := range cfg.LAN {
		if !l.Share.Enabled {
			continue
		}
		for _, s := range l.Share.Subnets {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				a, err2 := netip.ParseAddr(s)
				if err2 != nil {
					continue
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			subs = append(subs, p)
		}
	}
	return forward.Decide(subs, routes, local)
}

// FakeIPRange — диапазон fake-IP ЛВС (inet4 only).
const FakeIPRange = "198.18.0.0/15"

// FakeSuffixes — суффиксы доменов для правил sing-box из шаблонов lan[].share.domains ("*.x", "x"); прочие шаблоны со
// звёздочкой пропускаются. Результат отсортирован, без повторов.
func FakeSuffixes(domains []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range domains {
		d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), "*.")
		if d == "" || strings.ContainsAny(d, "*?[") || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// renderLAN — часть ЛВС (N2, повтор tun.py): tun-in RA3-LAN только на подсети клиники → socks во внутренний
// SOCKS forward (lan-out). DNS/NRPT/hosts не трогаем.
func renderLAN(rc api.RenderContext) (api.Part, error) {
	if rc.LANSocks == "" {
		return api.Part{}, errors.New("singbox: lan: нет внутреннего SOCKS")
	}
	host, port, err := net.SplitHostPort(rc.LANSocks)
	if err != nil {
		return api.Part{}, errors.New("singbox: lan: неверный адрес SOCKS")
	}
	pn, _ := toInt(port)
	nets := rc.LANNets
	if !rc.LANNetsSet {
		nets, _ = LANSubnets(rc.Cfg, nil)
	}
	fakeSuffix := FakeSuffixes(rc.LANFake)
	if len(nets) == 0 && len(fakeSuffix) == 0 {
		return api.Part{}, errors.New("singbox: lan: нет подсетей")
	}
	routeNets := append([]string(nil), nets...)
	rules := []m{}
	var dns map[string]any
	if len(fakeSuffix) > 0 {
		// Подсеть клиники занята другой сетью на ПК: имена клиники получают fake-IP (формат sing-box 1.12+, тип fakeip),
		// диапазон идёт в наш TUN → lan-out; настоящий адрес разрешает сервер (SOCKS с именем). DNS ПК не трогаем.
		routeNets = append(routeNets, FakeIPRange)
		rules = append(rules,
			m{"protocol": "dns", "action": "hijack-dns"},
			m{"domain_suffix": fakeSuffix, "outbound": "lan-out"})
		dns = map[string]any{
			"servers": []m{{"type": "fakeip", "tag": "dns-fake", "inet4_range": FakeIPRange}, {"type": "local", "tag": "dns-sys"}},
			"rules":   []m{{"domain_suffix": fakeSuffix, "action": "route", "server": "dns-fake"}},
			"final":   "dns-sys",
		}
	}
	rules = append(rules, m{"ip_cidr": routeNets, "outbound": "lan-out"})
	name := AdapterName(rc.Instance, "lan")
	if name == "" {
		return api.Part{}, errors.New("singbox: lan: instance")
	}
	return api.Part{
		Inbounds: []m{{"type": "tun", "tag": "lan-in", "interface_name": name, "address": []string{"172.19.9.1/30"}, "mtu": 1400,
			// dns_mode=disabled (sing-box 1.14): не вешать 172.19.9.2 DNS-сервером на адаптер и не перехватывать порт 53.
			// Чужой TUN со strict_route (Happ) блокирует любой порт 53 мимо себя (WFP "block ipv4 dns") — DNS на нашем
			// адаптере никогда не отвечал бы, а системный резолвер ждал бы его. DNS ПК идёт как раньше, мимо нас.
			"dns_mode": "disabled", "auto_route": true, "strict_route": false, "route_address": routeNets}},
		Outbounds: []m{{"type": "socks", "tag": "lan-out", "server": host, "server_port": pn, "version": "5"}},
		Rules:     rules,
		DNS:       dns,
	}, nil
}
