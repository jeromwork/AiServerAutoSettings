package singbox

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

// Проверки программы идут через локальный вход vpn-probe → vpn-out; правило первое (раньше process_name → vpn-direct).
func TestRenderVPNProbeInbound(t *testing.T) {
	rc := vpnRC(false, false, "")
	rc.ChanPort = 18555
	v, _ := renderVPNOut(t, rc)
	if len(v.Inbounds) != 2 || v.Inbounds[1]["tag"] != VPNProbeInbound || v.Inbounds[1]["type"] != "mixed" || v.Inbounds[1]["listen"] != "127.0.0.1" {
		t.Fatalf("входы: %v", v.Inbounds)
	}
	if p, _ := v.Inbounds[1]["listen_port"].(float64); int(p) != 18555 {
		t.Fatalf("порт: %v", v.Inbounds[1])
	}
	r0 := v.Route.Rules[0]
	if in, _ := r0["inbound"].([]any); len(in) != 1 || in[0] != VPNProbeInbound || r0["outbound"] != "vpn-out" {
		t.Fatalf("первое правило: %v", r0)
	}
	rc.ChanPort = 0
	if v, _ = renderVPNOut(t, rc); len(v.Inbounds) != 1 {
		t.Fatalf("без порта входа проверок быть не должно: %v", v.Inbounds)
	}
}

func wsCfg(n int) *api.Config {
	ch := json.RawMessage(`{"outbounds":[{"type":"vless","tag":"x","server":"203.0.113.1","server_port":443,"uuid":"u"}]}`)
	cfg := &api.Config{}
	cfg.Paths.Channel = ch
	cfg.Paths.WSEntries = []map[string]any{{"name": "sslip", "host": "h.sslip.io", "address": "203.0.113.1", "port": float64(2053), "path": "/p"}}
	for i := 0; i < n; i++ {
		cfg.Paths.Relays = append(cfg.Paths.Relays, map[string]any{"name": fmt.Sprintf("r%d", i), "host": "198.51.100.1", "port": float64(8443 + i)})
	}
	return cfg
}

func pathNames(ps []chanPath) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.name)
	}
	return strings.Join(s, ",")
}

func TestBuildPathsWSPresent(t *testing.T) {
	ps, miss, err := buildPaths(wsCfg(2), "203.0.113.1")
	if err != nil || !strings.Contains(pathNames(ps), "ws-sslip") || len(miss) != 0 {
		t.Fatalf("%v %v %s", err, miss, pathNames(ps))
	}
}

// Переполнение maxPaths не должно выкидывать WS-вход и прямые пути; факт отсечения попадает в miss.
func TestBuildPathsTruncationKeepsDirect(t *testing.T) {
	ps, miss, err := buildPaths(wsCfg(80), "203.0.113.1")
	if err != nil {
		t.Fatal(err)
	}
	got := pathNames(ps)
	for _, n := range []string{"ws-sslip", "ssh-direct", "vless-direct"} {
		if !strings.Contains(","+got+",", ","+n+",") {
			t.Fatalf("нет %s: %s", n, got)
		}
	}
	if len(ps) != maxPaths || miss["_maxPaths"] == "" {
		t.Fatalf("len=%d miss=%v", len(ps), miss)
	}
}

func TestBuildPathsMissReported(t *testing.T) {
	cfg := wsCfg(0)
	cfg.Paths.WSEntries = append(cfg.Paths.WSEntries, map[string]any{"name": "bad", "host": "h"})
	_, miss, _ := buildPaths(cfg, "203.0.113.1")
	if miss["ws-bad"] == "" {
		t.Fatalf("miss: %v", miss)
	}
}

// relay-пути (sparfum) в vpn-out всегда после прямых/ws-; исключённый мост пропадает, пока остаётся хоть один.
func TestVPNSelectRelayLastAndExclude(t *testing.T) {
	cfg := wsCfg(2)
	cfg.Servers = []api.Server{{Host: "203.0.113.1", Port: 22}}
	sel, err := vpnSelectEx(cfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	seenRelay := false
	for _, f := range sel.finals {
		if api.IsRelayPath(f) {
			seenRelay = true
		} else if seenRelay {
			t.Fatalf("не-relay %s после relay: %v", f, sel.finals)
		}
	}
	if !seenRelay {
		t.Fatalf("нет relay: %v", sel.finals)
	}
	sel2, _ := vpnSelectEx(cfg, false, nil, []string{"ws-sslip"})
	if strings.Contains(strings.Join(sel2.finals, ","), "ws-sslip") || len(sel2.finals) != len(sel.finals)-1 {
		t.Fatalf("исключение: %v", sel2.finals)
	}
	sel3, _ := vpnSelectEx(cfg, false, nil, sel.finals)
	if len(sel3.finals) != len(sel.finals) {
		t.Fatalf("исключение всех игнорируется: %v", sel3.finals)
	}
}
