package singbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

func lanRC() api.RenderContext {
	return api.RenderContext{
		Cfg: &api.Config{
			Servers: []api.Server{{Host: "203.0.113.9", Port: 22}},
			LAN:     []api.LANCfg{{Share: api.LANShare{Enabled: true, Subnets: []string{"10.250.0.0/24"}}}},
		},
		Instance: "0123456789abcdef0123456789abcdef", ChanPort: 1081, ClashPort: 9090, ClashSecret: "s",
		LANSocks: "127.0.0.1:1090", Effective: api.Effective{LAN: true},
	}
}

// TUN ЛВС не регистрирует DNS на адаптере и не перехватывает порт 53 (иначе чужой strict-TUN глушит запросы).
func TestRenderLANNoDNS(t *testing.T) {
	b, err := Render(lanRC())
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Inbounds []map[string]any `json:"inbounds"`
		Route    struct {
			Rules []map[string]any `json:"rules"`
		} `json:"route"`
		DNS map[string]any `json:"dns"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var lan map[string]any
	for _, in := range v.Inbounds {
		if in["tag"] == "lan-in" {
			lan = in
		}
	}
	if lan == nil || lan["dns_mode"] != "disabled" {
		t.Fatalf("lan-in без dns_mode=disabled: %s", b)
	}
	for _, r := range v.Route.Rules {
		if r["action"] == "hijack-dns" {
			t.Fatalf("hijack-dns не нужен: %s", b)
		}
	}
	if v.DNS != nil {
		t.Fatalf("секция dns не нужна: %s", b)
	}
	if p, err := exec.LookPath("sing-box"); err == nil {
		f := filepath.Join(t.TempDir(), "c.json")
		os.WriteFile(f, b, 0600)
		if out, err := exec.Command(p, "check", "-c", f).CombinedOutput(); err != nil {
			t.Fatalf("sing-box check: %v %s", err, out)
		}
	}
}

func fakeRC(fake []string) api.RenderContext {
	rc := lanRC()
	rc.LANFake = fake
	return rc
}

func renderMap(t *testing.T, rc api.RenderContext) (map[string]any, []byte) {
	t.Helper()
	b, err := Render(rc)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v, b
}

// Подсеть занята другой сетью (исход other/noanswer/unknown): fakeip-сервер (формат 1.12+), правило доменов на него,
// диапазон в route_address TUN и в маршрут lan-out.
func TestRenderLANFakeIP(t *testing.T) {
	v, b := renderMap(t, fakeRC([]string{"*.clinic.example", "clinic.example", "a*b.example"}))
	dns, _ := v["dns"].(map[string]any)
	if dns == nil {
		t.Fatalf("нет dns: %s", b)
	}
	srv, _ := dns["servers"].([]any)
	var fake map[string]any
	for _, x := range srv {
		if mm := x.(map[string]any); mm["tag"] == "dns-fake" {
			fake = mm
		}
	}
	if fake == nil || fake["type"] != "fakeip" || fake["inet4_range"] != "198.18.0.0/15" || fake["inet6_range"] != nil {
		t.Fatalf("fakeip-сервер: %v", fake)
	}
	rules, _ := dns["rules"].([]any)
	r := rules[0].(map[string]any)
	if r["server"] != "dns-fake" || r["action"] != "route" || len(r["domain_suffix"].([]any)) != 1 || r["domain_suffix"].([]any)[0] != "clinic.example" {
		t.Fatalf("правило dns: %v", r)
	}
	if dns["final"] != "dns-sys" {
		t.Fatalf("final: %v", dns["final"])
	}
	var tunNets []any
	for _, in := range v["inbounds"].([]any) {
		if mm := in.(map[string]any); mm["tag"] == "lan-in" {
			tunNets = mm["route_address"].([]any)
		}
	}
	has := false
	for _, n := range tunNets {
		has = has || n == "198.18.0.0/15"
	}
	if !has || len(tunNets) != 2 || tunNets[0] != "10.250.0.0/24" {
		t.Fatalf("route_address: %v", tunNets)
	}
	if v["route"].(map[string]any)["default_domain_resolver"] != "dns-sys" {
		t.Fatalf("default_domain_resolver: %s", b)
	}
	if p, err := exec.LookPath("sing-box"); err == nil {
		f := filepath.Join(t.TempDir(), "c.json")
		os.WriteFile(f, b, 0600)
		if out, err := exec.Command(p, "check", "-c", f).CombinedOutput(); err != nil {
			t.Fatalf("sing-box check: %v: %s", err, out)
		}
	}
}

// Исход same / нет уступленных частей: ни fakeip, ни его диапазона.
func TestRenderLANNoFakeIP(t *testing.T) {
	for _, fk := range [][]string{nil, {}, {"*.*"}} {
		v, b := renderMap(t, fakeRC(fk))
		if v["dns"] != nil || strings.Contains(string(b), "198.18.") || strings.Contains(string(b), "fakeip") {
			t.Fatalf("лишний fakeip: %s", b)
		}
	}
}

// Все подсети уступлены, но нужен fake-IP: TUN поднимается только на диапазон fake-IP.
func TestRenderLANFakeOnly(t *testing.T) {
	rc := fakeRC([]string{"clinic.example"})
	rc.LANNets, rc.LANNetsSet = nil, true
	v, b := renderMap(t, rc)
	if !strings.Contains(string(b), `"route_address":["198.18.0.0/15"]`) || v["dns"] == nil {
		t.Fatalf("%s", b)
	}
}
