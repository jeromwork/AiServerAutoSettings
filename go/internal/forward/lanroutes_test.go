package forward

import (
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"
)

func pfx(ss ...string) []netip.Prefix {
	var o []netip.Prefix
	for _, s := range ss {
		o = append(o, netip.MustParsePrefix(s))
	}
	return o
}

func read(t *testing.T, n string) []byte {
	b, err := os.ReadFile("testdata/" + n)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ownRA(i string) bool { return strings.HasPrefix(i, "ra3") || i == "172.19.9.1" || i == "utun5" }

func has(rs []Route, p, iface string) bool {
	for _, r := range rs {
		if r.Prefix == netip.MustParsePrefix(p) && r.Iface == iface {
			return true
		}
	}
	return false
}

func TestParsers(t *testing.T) {
	l, err := ParseLinuxRoutes(read(t, "linux_openvpn.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !has(l, "192.168.88.0/24", "tun0") || !has(l, "10.77.0.0/16", "wg0") || !has(l, "192.168.80.0/20", "ra3-lan") {
		t.Fatalf("linux: %v", l)
	}
	for _, r := range l {
		if r.Iface == "lo" || r.Prefix.String() == "192.168.1.23/32" || r.Prefix.Bits() == 0 || r.Prefix.Addr().String() == "10.99.0.0" {
			t.Fatalf("linux: лишний %v", r)
		}
	}
	d := ParseDarwinRoutes(read(t, "darwin_netstat.txt"))
	if !has(d, "10.8.0.0/24", "utun4") || !has(d, "192.168.88.0/24", "utun4") || !has(d, "192.168.1.0/24", "en0") || !has(d, "169.254.0.0/16", "en0") || !has(d, "127.0.0.0/8", "lo0") || !has(d, "192.168.1.1/32", "en0") {
		t.Fatalf("darwin: %v", d)
	}
	for _, r := range d {
		if r.Prefix.Addr().As4()[0] >= 224 || r.Prefix.Bits() == 0 {
			t.Fatalf("darwin: лишний %v", r)
		}
	}
	w := ParseWindowsRoutes(read(t, "windows_route_print.txt"))
	if !has(w, "192.168.88.0/24", "10.8.0.6") || !has(w, "192.168.80.0/20", "172.19.9.1") || !has(w, "192.168.1.0/24", "192.168.1.23") {
		t.Fatalf("windows: %v", w)
	}
	for _, r := range w {
		if r.Prefix.Addr().As4()[0] >= 224 || r.Prefix.Bits() == 0 {
			t.Fatalf("windows: лишний %v", r)
		}
	}
}

func decideOn(t *testing.T, rs []Route, subs ...string) ([]netip.Prefix, []Ceded) {
	return Decide(pfx(subs...), MarkOwn(rs, ownRA), nil)
}

func TestOpenVPNInsideBig(t *testing.T) {
	want := pfx("192.168.80.0/21", "192.168.88.0/24") // /20 минус 192.168.88.0/24 не должно оставить 88.0/24
	_ = want
	for name, rs := range map[string][]Route{
		"linux":   mustLinux(t),
		"darwin":  ParseDarwinRoutes(read(t, "darwin_netstat.txt")),
		"windows": ParseWindowsRoutes(read(t, "windows_route_print.txt")),
	} {
		ours, ceded := decideOn(t, rs, "192.168.80.0/20")
		// /20 = 80.0–95.255; вычесть 88.0/24 → 80.0/21, 89.0/24, 90.0/23, 92.0/22
		exp := pfx("192.168.80.0/21", "192.168.89.0/24", "192.168.90.0/23", "192.168.92.0/22")
		if name == "darwin" { // на macOS наш адаптер в фикстуре без 80.0/20, всё то же
		}
		if !reflect.DeepEqual(ours, exp) {
			t.Fatalf("%s ours=%v", name, ours)
		}
		if len(ceded) != 1 || ceded[0].Prefix != netip.MustParsePrefix("192.168.88.0/24") {
			t.Fatalf("%s ceded=%v", name, ceded)
		}
	}
}

func mustLinux(t *testing.T) []Route {
	r, err := ParseLinuxRoutes(read(t, "linux_openvpn.json"))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFullTunnelAllOurs(t *testing.T) {
	rs, err := ParseLinuxRoutes(read(t, "linux_wg_full.json"))
	if err != nil {
		t.Fatal(err)
	}
	ours, ceded := Decide(pfx("192.168.88.0/24", "10.5.0.0/16"), rs, nil)
	if !reflect.DeepEqual(ours, pfx("10.5.0.0/16", "192.168.88.0/24")) || len(ceded) != 0 {
		t.Fatalf("%v %v", ours, ceded)
	}
}

func TestHomeSameSubnet(t *testing.T) {
	rs := []Route{{Prefix: netip.MustParsePrefix("192.168.88.0/24"), Iface: "en0"}}
	ours, ceded := Decide(pfx("192.168.88.0/24"), rs, nil)
	if len(ours) != 0 || len(ceded) != 1 || ceded[0].Iface != "en0" {
		t.Fatalf("%v %v", ours, ceded)
	}
	// кабель: только адрес ПК
	ours, ceded = Decide(pfx("192.168.88.0/24"), nil, pfx("192.168.88.7/24"))
	if len(ours) != 0 || len(ceded) != 1 {
		t.Fatalf("%v %v", ours, ceded)
	}
}

func TestOwnTunNotForeign(t *testing.T) {
	rs := []Route{{Prefix: netip.MustParsePrefix("192.168.88.0/24"), Iface: "ra3-lan", Own: true}}
	ours, ceded := Decide(pfx("192.168.88.0/24"), rs, nil)
	if len(ours) != 1 || len(ceded) != 0 {
		t.Fatalf("%v %v", ours, ceded)
	}
}

func TestNoForeign(t *testing.T) {
	ours, ceded := Decide(pfx("10.1.0.0/16", "10.1.0.0/16", "172.16.5.4/32"), []Route{{Prefix: netip.MustParsePrefix("10.2.0.0/16"), Iface: "x"}}, nil)
	if !reflect.DeepEqual(ours, pfx("10.1.0.0/16", "172.16.5.4/32")) || len(ceded) != 0 {
		t.Fatalf("%v %v", ours, ceded)
	}
}
