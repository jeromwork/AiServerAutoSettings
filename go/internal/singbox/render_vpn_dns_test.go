package singbox

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderVPNDNSViaServer(t *testing.T) {
	rc := vpnRC(false, false, "")
	rc.Cfg.VPN.DNSViaServer = true
	v, raw := renderVPNOut(t, rc)
	if v.Inbounds[0]["dns_mode"] != nil {
		t.Fatalf("с галочкой dns_mode не задаётся (адаптер получает DNS TUN): %s", raw)
	}
	var full struct {
		DNS struct {
			Servers []map[string]any `json:"servers"`
			Final   string           `json:"final"`
		} `json:"dns"`
		Route struct {
			Resolver string `json:"default_domain_resolver"`
		} `json:"route"`
	}
	if err := json.Unmarshal([]byte(raw), &full); err != nil {
		t.Fatal(err)
	}
	s := full.DNS.Servers
	if full.DNS.Final != "remote" || len(s) != 2 || s[0]["type"] != "https" || s[0]["server"] != "8.8.8.8" || s[0]["detour"] != "vpn-out" || full.Route.Resolver != "local" {
		t.Fatalf("секция dns: %s", raw)
	}
	// hijack-dns: после правил «мимо туннеля» для процессов канала и sniff, до приватных сетей и прочих исключений.
	hij, priv := -1, -1
	for i, r := range v.Route.Rules {
		if r["action"] == "hijack-dns" && hij < 0 {
			hij = i
		}
		if r["ip_is_private"] == true {
			priv = i
		}
	}
	if hij < 0 || priv < 0 || hij > priv || v.Route.Rules[hij]["protocol"] != "dns" || v.Route.Rules[hij+1]["port"] != float64(53) {
		t.Fatalf("правила hijack-dns: %s", raw)
	}
	if v.Route.Rules[hij-1]["action"] != "sniff" {
		t.Fatalf("hijack-dns без sniff перед ним: %s", raw)
	}
}

func TestRenderVPNNoDNSViaServer(t *testing.T) {
	v, raw := renderVPNOut(t, vpnRC(false, false, ""))
	if v.Inbounds[0]["dns_mode"] != "disabled" || strings.Contains(raw, `"dns":`) || strings.Contains(raw, "hijack-dns") {
		t.Fatalf("без галочки: dns_mode=disabled, без dns и hijack: %s", raw)
	}
}
