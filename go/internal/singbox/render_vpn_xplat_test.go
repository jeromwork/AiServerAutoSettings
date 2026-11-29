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

// Ключевые поля VPN-конфига по ОС: dns_mode disabled везде, auto_redirect только Linux+галочка,
// vpn-probe и hijack-dns не зависят от ОС. Если есть sing-box — конфиг проходит `sing-box check`.
func TestRenderVPNPlatformMatrix(t *testing.T) {
	old := vpnGOOS
	defer func() { vpnGOOS = old }()
	sb, _ := exec.LookPath("sing-box")
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, lock := range []bool{false, true} {
			for _, dns := range []bool{false, true} {
				for _, iface := range []string{"", "en0"} {
					vpnGOOS = goos
					rc := vpnRC(lock, lock, iface)
					rc.Cfg.VPN.DNSViaServer = dns
					rc.ChanPort = 18555
					v, raw := renderVPNOutNoGeo(t, rc)
					tun := v.Inbounds[0]
					name := goos
					if tun["dns_mode"] != "disabled" {
						t.Fatalf("%s: dns_mode=%v", name, tun["dns_mode"])
					}
					if ar, _ := tun["auto_redirect"].(bool); ar != (goos == "linux" && lock) {
						t.Fatalf("%s lock=%v: auto_redirect=%v", name, lock, ar)
					}
					if len(v.Inbounds) != 2 || v.Inbounds[1]["tag"] != VPNProbeInbound {
						t.Fatalf("%s: нет vpn-probe", name)
					}
					if has := containsStr(raw, "hijack-dns"); has != dns {
						t.Fatalf("%s dns=%v: hijack-dns=%v", name, dns, has)
					}
					if (iface != "") != containsStr(raw, `"default_interface":"en0"`) {
						t.Fatalf("%s: default_interface/auto_detect: %s", name, raw)
					}
					if sb != "" {
						p := filepath.Join(t.TempDir(), "c.json")
						_ = os.WriteFile(p, []byte(raw), 0600)
						if out, err := exec.Command(sb, "check", "-c", p).CombinedOutput(); err != nil {
							t.Fatalf("sing-box check %s lock=%v dns=%v iface=%q: %v\n%s", goos, lock, dns, iface, err, out)
						}
					}
				}
			}
		}
	}
}

var _ = api.RenderContext{}

func containsStr(s, sub string) bool { return len(sub) > 0 && strings.Index(s, sub) >= 0 }

func renderVPNOutNoGeo(t *testing.T, rc api.RenderContext) (vpnOut, string) {
	t.Helper()
	b, err := RenderVPN(rc)
	if err != nil {
		t.Fatal(err)
	}
	var v vpnOut
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v, string(b)
}
