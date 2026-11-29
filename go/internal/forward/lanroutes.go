package forward

import (
	"bufio"
	"encoding/json"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// Route — одна строка таблицы маршрутов ПК (IPv4). Own — маршрут через наш TUN.
type Route struct {
	Prefix netip.Prefix
	Iface  string
	Own    bool
}

// Ceded — часть подсети, которую занимает чужой маршрут и которую мы не забираем.
type Ceded struct {
	Prefix netip.Prefix
	Iface  string
}

// Decide делит подсети клиники на то, что берёт наша ЛВС (ours), и то, что уже ведёт чужой маршрут
// или лежит на самом ПК (ceded). Чужой — маршрут не Own с длиной префикса > 0 (default, 0/1+128/1 полного VPN не в счёт).
// Адрес ПК в подсети (кабель/домашняя сеть) — чужой маршрут через его интерфейс (Iface "local").
// Подсеть режется по частям: из неё вычитаются чужие префиксы, остаток минимальным набором — в ours.
func Decide(subnets []netip.Prefix, routes []Route, pcAddrs []netip.Prefix) (ours []netip.Prefix, ceded []Ceded) {
	var foreign []Route
	for _, r := range routes {
		if r.Own || !r.Prefix.IsValid() || r.Prefix.Bits() <= 1 {
			// 0/0, а также 0/1 и 128/1 (полный VPN) не считаются
			continue
		}
		foreign = append(foreign, Route{r.Prefix.Masked(), r.Iface, false})
	}
	for _, a := range pcAddrs {
		if a.IsValid() {
			foreign = append(foreign, Route{a.Masked(), "local", false})
		}
	}
	seenC := map[string]bool{}
	seenS := map[string]bool{}
	for _, s := range subnets {
		if !s.IsValid() {
			continue
		}
		s = s.Masked()
		if seenS[s.String()] {
			continue
		}
		seenS[s.String()] = true
		rest := []netip.Prefix{s}
		for _, f := range foreign {
			if !f.Prefix.Overlaps(s) {
				continue
			}
			cp := f.Prefix
			if s.Bits() > cp.Bits() {
				cp = s
			}
			if k := cp.String() + "@" + f.Iface; !seenC[k] {
				seenC[k] = true
				ceded = append(ceded, Ceded{cp, f.Iface})
			}
			var next []netip.Prefix
			for _, p := range rest {
				next = append(next, subtractPrefix(p, f.Prefix)...)
			}
			rest = next
		}
		ours = append(ours, rest...)
	}
	sort.SliceStable(ours, func(i, j int) bool { return ours[i].Addr().Less(ours[j].Addr()) })
	sort.SliceStable(ceded, func(i, j int) bool { return ceded[i].Prefix.Addr().Less(ceded[j].Prefix.Addr()) })
	return ours, ceded
}

// subtractPrefix — p без q минимальным набором префиксов.
func subtractPrefix(p, q netip.Prefix) []netip.Prefix {
	if !p.Overlaps(q) {
		return []netip.Prefix{p}
	}
	if q.Bits() <= p.Bits() {
		return nil
	}
	// q строго внутри p: делим p пополам, половину без q оставляем, в другую заходим
	a := p.Addr()
	bits := p.Bits() + 1
	lo := netip.PrefixFrom(a, bits).Masked()
	hi := netip.PrefixFrom(setBit(a, p.Bits()), bits).Masked()
	if lo.Overlaps(q) {
		return append([]netip.Prefix{hi}, subtractPrefix(lo, q)...)
	}
	return append(subtractPrefix(hi, q), lo)
}

func setBit(a netip.Addr, i int) netip.Addr {
	b := a.AsSlice()
	b[i/8] |= 0x80 >> (i % 8)
	r, _ := netip.AddrFromSlice(b)
	return r
}

// MarkOwn помечает маршруты через наши адаптеры (по имени/адресу интерфейса, как его дала система).
func MarkOwn(routes []Route, own func(iface string) bool) []Route {
	for i := range routes {
		routes[i].Own = own(routes[i].Iface)
	}
	return routes
}

func parseDst(s string) (netip.Prefix, bool) {
	if strings.Contains(s, ":") {
		return netip.Prefix{}, false
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, 32), true
	}
	return netip.Prefix{}, false
}

// ParseLinuxRoutes — вывод `ip -j route show table all` (все таблицы, кроме local/broadcast).
func ParseLinuxRoutes(data []byte) ([]Route, error) {
	var raw []struct {
		Dst   string `json:"dst"`
		Dev   string `json:"dev"`
		Table string `json:"table"`
		Type  string `json:"type"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	var out []Route
	for _, r := range raw {
		if r.Table == "local" || r.Table == "255" {
			continue
		}
		switch r.Type {
		case "local", "broadcast", "multicast", "anycast", "unreachable", "blackhole", "prohibit", "throw", "nat":
			continue
		}
		if r.Dst == "" || r.Dst == "default" {
			continue
		}
		if p, ok := parseDst(r.Dst); ok {
			out = append(out, Route{Prefix: p, Iface: r.Dev})
		}
	}
	return out, nil
}

// ParseDarwinRoutes — вывод `netstat -rn -f inet` (macOS): сокращённые адреса вида 10.1/16, 192.168.88, 127.
func ParseDarwinRoutes(data []byte) []Route {
	var out []Route
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[0] == "Destination" || f[0] == "default" {
			continue
		}
		flags, iface := f[2], f[3]
		if strings.ContainsAny(flags, "RB") { // reject / blackhole
			continue
		}
		dst := f[0]
		bits := -1
		if i := strings.IndexByte(dst, '/'); i >= 0 {
			n, err := strconv.Atoi(dst[i+1:])
			if err != nil {
				continue
			}
			bits, dst = n, dst[:i]
		}
		parts := strings.Split(dst, ".")
		if len(parts) > 4 {
			continue
		}
		n := len(parts)
		for len(parts) < 4 {
			parts = append(parts, "0")
		}
		a, err := netip.ParseAddr(strings.Join(parts, "."))
		if err != nil || !a.Is4() {
			continue
		}
		if bits < 0 {
			if strings.Contains(flags, "H") || n == 4 {
				bits = 32
			} else {
				bits = 8 * n
			}
		}
		if a.As4()[0] >= 224 { // multicast / broadcast
			continue
		}
		p, err := a.Prefix(bits)
		if err != nil {
			continue
		}
		out = append(out, Route{Prefix: p, Iface: iface})
	}
	return out
}

// ParseWindowsRoutes — раздел "Active Routes" вывода `route print -4`. Iface — IPv4-адрес интерфейса (как в таблице).
func ParseWindowsRoutes(data []byte) []Route {
	var out []Route
	active := false
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "Active Routes") {
			active = true
			continue
		}
		if strings.HasPrefix(line, "Persistent Routes") {
			active = false
		}
		if !active {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		a, err1 := netip.ParseAddr(f[0])
		m, err2 := netip.ParseAddr(f[1])
		if err1 != nil || err2 != nil || !a.Is4() || !m.Is4() {
			continue
		}
		mb := m.As4()
		ones := 0
		for _, b := range mb {
			for ; b&0x80 != 0; b <<= 1 {
				ones++
			}
		}
		if a.As4()[0] >= 224 || ones == 0 {
			continue
		}
		p, err := a.Prefix(ones)
		if err != nil {
			continue
		}
		out = append(out, Route{Prefix: p, Iface: f[3]})
	}
	return out
}
