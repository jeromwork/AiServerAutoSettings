package singbox

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

// Конфиг разбирается с UseNumber (config.decodeJSON): числа приходят как json.Number, а не float64.
func TestToIntAcceptsAllNumberKinds(t *testing.T) {
	for _, v := range []any{json.Number("2053"), json.Number("2053.0"), float64(2053), 2053, int64(2053), "2053", " 2053 "} {
		if n, ok := toInt(v); !ok || n != 2053 {
			t.Fatalf("%T %v: %d %v", v, v, n, ok)
		}
	}
	for _, v := range []any{nil, "x", json.Number("x"), true} {
		if _, ok := toInt(v); ok {
			t.Fatalf("%T %v принято", v, v)
		}
	}
}

// Пути из JSON так, как их читает программа (UseNumber) и после круга сохранения active.json.
func TestBuildPathsFromParsedJSON(t *testing.T) {
	src := []byte(`{"wsEntries":[{"name":"sslip","host":"h.sslip.io","address":"203.0.113.1","port":2053,"path":"/p"}],
		"relays":[{"name":"sparfum","host":"77.91.72.183","port":8443,"enabled":true}]}`)
	for round := 0; round < 2; round++ {
		dec := json.NewDecoder(bytes.NewReader(src))
		dec.UseNumber()
		var raw map[string][]map[string]any
		if err := dec.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		cfg := wsCfg(0)
		cfg.Paths.WSEntries, cfg.Paths.Relays = raw["wsEntries"], raw["relays"]
		ps, miss, err := buildPaths(cfg, "203.0.113.1")
		got := pathNames(ps)
		if err != nil || len(miss) != 0 || !strings.Contains(got, "ws-sslip") || !strings.Contains(got, "relay") {
			t.Fatalf("круг %d: %v %v %s", round, err, miss, got)
		}
		src, _ = json.Marshal(raw) // как запись в active.json и повторное чтение
	}
	_ = api.Config{}
}
