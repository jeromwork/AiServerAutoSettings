package singbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Запасной DNS (dns-fallback): detour на пустой direct sing-box отвергает при старте — конфиг не должен его содержать.
func TestRenderVPNDNSFallbackValid(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		rc := foreignRC(foreign, "Wi-Fi")
		rc.Cfg.VPN.Nodes = map[string]json.RawMessage{"n1": json.RawMessage(`{"type":"vless","server":"203.0.113.7","server_port":443,"uuid":"u","tls":{"enabled":true,"server_name":"example.com"}}`)}
		rc.Cfg.VPN.DNSViaServer = true
		rc.DNSDirect = true
		_, raw := renderVPNOutNoGeo(t, rc)
		var v struct {
			DNS struct {
				Servers []map[string]any `json:"servers"`
			} `json:"dns"`
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		var direct map[string]any
		for _, o := range v.Outbounds {
			if o["tag"] == "vpn-direct" {
				direct = o
			}
		}
		found := false
		for _, s := range v.DNS.Servers {
			if s["tag"] != "fallback" {
				continue
			}
			found = true
			if s["detour"] == "vpn-direct" && direct["bind_interface"] == nil {
				t.Fatalf("foreign=%v: detour на пустой direct: %s", foreign, raw)
			}
		}
		if !found {
			t.Fatalf("foreign=%v: нет fallback", foreign)
		}
		bin, err := exec.LookPath("sing-box")
		if err != nil {
			continue // без бинарника — только структурная проверка выше
		}
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(bin, "check", "-c", p).CombinedOutput(); err != nil {
			t.Fatalf("foreign=%v: sing-box check: %v\n%s", foreign, err, out)
		}
	}
}
