package singbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderVPNDNSViaServer(t *testing.T) {
	rc := vpnRC(false, false, "")
	rc.Cfg.VPN.DNSViaServer = true
	v, raw := renderVPNOut(t, rc)
	if v.Inbounds[0]["dns_mode"] != "disabled" {
		t.Fatalf("dns_mode=disabled всегда: %s", raw)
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

// DNS при мёртвых мостах не висит: с галочкой перекрытия — быстрый отказ (predefined REFUSED), без галочки при неподтверждённом
// выходе — запасной прямой resolver; в норме — DoH через vpn-out. На трёх ОС и проходит sing-box check.
func TestRenderVPNDNSFallbackModes(t *testing.T) {
	old := vpnGOOS
	defer func() { vpnGOOS = old }()
	sb, _ := exec.LookPath("sing-box")
	cases := []struct {
		name           string
		lock, block    bool
		direct         bool
		final, srvType string
		reject         bool
	}{
		{"normal", false, false, false, "remote", "", false},
		{"direct-fallback", false, false, true, "fallback", "udp", false},
		{"lock-blocked", true, true, false, "remote", "", true},
		{"lock-unblocked-ignores-direct", true, false, true, "remote", "", false},
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, tc := range cases {
			vpnGOOS = goos
			rc := vpnRC(tc.lock, tc.block, "")
			rc.Cfg.VPN.DNSViaServer = true
			rc.DNSDirect = tc.direct
			_, raw := renderVPNOutNoGeo(t, rc)
			var full struct {
				DNS struct {
					Servers []map[string]any `json:"servers"`
					Final   string           `json:"final"`
					Rules   []map[string]any `json:"rules"`
				} `json:"dns"`
			}
			if err := json.Unmarshal([]byte(raw), &full); err != nil {
				t.Fatal(err)
			}
			if rej := len(full.DNS.Rules) == 1 && full.DNS.Rules[0]["action"] == "reject"; rej != tc.reject {
				t.Fatalf("%s/%s: быстрый отказ=%v, нужно %v: %s", goos, tc.name, rej, tc.reject, raw)
			}
			if full.DNS.Final != tc.final {
				t.Fatalf("%s/%s: final=%s %s", goos, tc.name, full.DNS.Final, raw)
			}
			if tc.srvType != "" {
				found := false
				for _, s := range full.DNS.Servers {
					if s["tag"] == tc.final && s["type"] == tc.srvType {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s/%s: нет сервера %s: %s", goos, tc.name, tc.final, raw)
				}
			}
			if sb != "" {
				p := filepath.Join(t.TempDir(), "c.json")
				_ = os.WriteFile(p, []byte(raw), 0600)
				if out, err := exec.Command(sb, "check", "-c", p).CombinedOutput(); err != nil {
					t.Fatalf("sing-box check %s/%s: %v\n%s", goos, tc.name, err, out)
				}
			}
		}
	}
}
