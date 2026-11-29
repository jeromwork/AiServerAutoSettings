package singbox

import (
	"encoding/json"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

func foreignRC(foreign bool, iface string) api.RenderContext {
	rc := vpnRC(false, false, iface)
	rc.Cfg.VPN.Nodes["n2"] = json.RawMessage(`{"type":"hysteria2","server":"203.0.113.8","server_port":443,"password":"p"}`)
	rc.Cfg.VPN.Nodes["n3"] = json.RawMessage(`{"type":"tuic","server":"203.0.113.9","server_port":443,"uuid":"u","password":"p"}`)
	rc.ForeignVPN = foreign
	return rc
}

func urltestOuts(t *testing.T, raw string) []string {
	t.Helper()
	var v struct {
		Outbounds []struct {
			Tag       string   `json:"tag"`
			Outbounds []string `json:"outbounds"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	for _, o := range v.Outbounds {
		if o.Tag == "vpn-out" {
			return o.Outbounds
		}
	}
	t.Fatal("нет vpn-out")
	return nil
}

func TestRenderVPNForeignKeepsUDPAndIface(t *testing.T) {
	v, raw := renderVPNOut(t, foreignRC(true, "Wi-Fi"))
	if got := urltestOuts(t, raw); len(got) != 3 {
		t.Fatalf("под чужим VPN UDP-мосты остаются (на ПК под Happ проходят hy2/tuic, TCP — нет), получили %v", got)
	}
	if !strings.Contains(raw, `"default_interface":"Wi-Fi"`) || strings.Contains(raw, "auto_detect_interface") {
		t.Fatalf("под чужим VPN мосты привязаны к физическому интерфейсу (core подставляет его в DefaultIface): %s", raw)
	}
	if !strings.Contains(raw, "route_exclude_address") {
		t.Fatalf("исключения серверов мостов из TUN должны остаться: %s", raw)
	}
	_ = v
	_, raw = renderVPNOut(t, foreignRC(false, "Wi-Fi"))
	if got := urltestOuts(t, raw); len(got) != 3 {
		t.Fatalf("без чужого VPN мосты прежние, получили %v", got)
	}
}

func TestVPNServerAddrFallbackToChannel(t *testing.T) {
	cfg := &api.Config{Servers: []api.Server{{Host: "203.0.113.5", Port: 22}}}
	if got := VPNServerAddr(cfg); got != "203.0.113.5:443" {
		t.Fatalf("адрес сервера канала, получили %q", got)
	}
	if got := VPNServerAddr(&api.Config{}); got != "" {
		t.Fatalf("нет ни узлов, ни канала: %q", got)
	}
}

// Причина «Работает поверх: Wi-Fi» под Happ: узлов vpn.nodes нет, мосты — пути канала; их серверы не попадали в
// route_exclude_address, после подъёма нашего TUN маршрут к ним вёл в наш адаптер и underlay становился физическим.
func TestRenderVPNExcludesChannelBridgeServers(t *testing.T) {
	rc := vpnRC(false, false, "happ-tun")
	rc.Cfg.VPN.Nodes = nil
	rc.Cfg.Servers = []api.Server{{Host: "203.0.113.5", Port: 22}}
	rc.Cfg.Paths.Channel = json.RawMessage(`{"outbounds":[{"type":"vless","server":"203.0.113.5","server_port":443,"uuid":"u"}]}`)
	_, raw := renderVPNOut(t, rc)
	if !strings.Contains(raw, `"203.0.113.5/32"`) {
		t.Fatalf("сервер моста канала должен быть в route_exclude_address: %s", raw)
	}
}

func TestRenderVPNNoForeignKeepsDefaultIface(t *testing.T) {
	_, raw := renderVPNOut(t, foreignRC(false, "Wi-Fi"))
	if !strings.Contains(raw, `"default_interface":"Wi-Fi"`) {
		t.Fatalf("без чужого VPN привязка к интерфейсу прежняя: %s", raw)
	}
	rc := foreignRC(false, "")
	_, raw = renderVPNOut(t, rc)
	if !strings.Contains(raw, `"auto_detect_interface":true`) {
		t.Fatalf("без интерфейса — auto_detect_interface: %s", raw)
	}
}

func TestDiagRedactHidesSecrets(t *testing.T) {
	var v any
	_ = json.Unmarshal([]byte(`{"outbounds":[{"type":"hysteria2","tag":"n","server":"203.0.113.8","password":"SECRET","uuid":"U"}]}`), &v)
	b, _ := json.Marshal(diagRedact(v, ""))
	got := string(b)
	if strings.Contains(got, "SECRET") || strings.Contains(got, `"U"`) || !strings.Contains(got, "203.0.113.8") {
		t.Fatalf("секреты скрыты, адрес виден: %s", got)
	}
}

func TestRenderVPNForeignBindsDirectOnly(t *testing.T) {
	rc := foreignRC(true, "Wi-Fi")
	rc.LogFile = "/tmp/vpn-singbox.log"
	_, raw := renderVPNOut(t, rc)
	var v struct {
		Log       map[string]any   `json:"log"`
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	for _, o := range v.Outbounds {
		b, has := o["bind_interface"]
		if o["tag"] == "vpn-direct" && b != "Wi-Fi" {
			t.Fatalf("vpn-direct без bind_interface: %v", o)
		}
		if o["tag"] != "vpn-direct" && has {
			t.Fatalf("мосты привязаны через route.default_interface, не bind_interface: %v", o)
		}
	}
	if v.Log["level"] != "debug" || v.Log["output"] != "/tmp/vpn-singbox.log" {
		t.Fatalf("log: %v", v.Log)
	}
}

// Кириллица в имени физического интерфейса: конфиг — UTF-8 без BOM, имя не экранируется.
func TestRenderVPNForeignCyrillicIface(t *testing.T) {
	_, raw := renderVPNOut(t, foreignRC(true, "Беспроводная сеть"))
	if !strings.Contains(raw, `"default_interface":"Беспроводная сеть"`) || strings.HasPrefix(raw, "\ufeff") {
		t.Fatalf("имя интерфейса: %s", raw)
	}
}

// Под чужим VPN ws-cdn/cdn исключены из urltest (домен резолвится мимо чужого VPN); без чужого — остаются.
func TestRenderVPNForeignDropsCDN(t *testing.T) {
	mk := func(foreign bool) []string {
		rc := foreignRC(foreign, "Wi-Fi")
		rc.Cfg.VPN.Nodes["ws-cdn-x"] = json.RawMessage(`{"type":"vless","server":"cdn.example.com","server_port":443,"uuid":"u"}`)
		_, raw := renderVPNOut(t, rc)
		return urltestOuts(t, raw)
	}
	for _, o := range mk(true) {
		if strings.HasPrefix(o, "ws-cdn-") {
			t.Fatalf("ws-cdn под чужим VPN: %v", o)
		}
	}
	if got := mk(false); len(got) != 4 {
		t.Fatalf("без чужого VPN ws-cdn остаётся: %v", got)
	}
}

// Под чужим VPN ws-sslip остаётся в vpn-out и при ранге, который его не содержит.
func TestVPNSelectForeignKeepsWS(t *testing.T) {
	cfg := wsCfg(2)
	cfg.Servers = []api.Server{{Host: "203.0.113.1", Port: 22}}
	for _, rank := range [][]string{nil, {"r0"}} {
		sel, err := vpnSelectOpt(cfg, true, rank)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(sel.finals, ","), "ws-sslip") {
			t.Fatalf("rank=%v: нет ws-sslip в %v", rank, sel.finals)
		}
	}
}

func TestRenderVPNTunDNSDisabled(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		_, raw := renderVPNOut(t, foreignRC(foreign, "Wi-Fi"))
		if !strings.Contains(raw, `"dns_mode":"disabled"`) {
			t.Fatalf("vpn-in без dns_mode=disabled (Windows ждал бы мёртвый DNS 172.19.8.2): %s", raw)
		}
	}
}
