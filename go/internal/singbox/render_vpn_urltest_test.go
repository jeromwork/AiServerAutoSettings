package singbox

import (
	"encoding/json"
	"testing"
	"time"
)

// Регрессия 3.0.35: interval urltest больше idle_timeout (30m по умолчанию) — sing-box падает на старте
// («interval must be less or equal than idle_timeout»), TUN VPN не поднимается. Оба поля обязаны быть заданы, interval <= idle_timeout.
func TestRenderVPNUrltestIntervalNotAboveIdleTimeout(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		_, raw := renderVPNOut(t, vpnRC(foreign, false, ""))
		var cfg struct {
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, o := range cfg.Outbounds {
			if o["type"] != "urltest" || o["tag"] != "vpn-out" {
				continue
			}
			found = true
			iv, e1 := time.ParseDuration(o["interval"].(string))
			idle, e2 := time.ParseDuration(asStr(o["idle_timeout"]))
			if e1 != nil || e2 != nil || iv > idle {
				t.Fatalf("foreign=%v: interval=%v idle_timeout=%v (%v %v)", foreign, o["interval"], o["idle_timeout"], e1, e2)
			}
		}
		if !found {
			t.Fatalf("foreign=%v: urltest vpn-out не найден", foreign)
		}
	}
}

func asStr(v any) string { s, _ := v.(string); return s }
