package singbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

func geoBox(t *testing.T, data []byte, ch chan bool) (*box, string) {
	t.Helper()
	old := embeddedGeoIP
	embeddedGeoIP = data
	t.Cleanup(func() { embeddedGeoIP = old })
	st := t.TempDir()
	s := &box{log: &fake.Logger{}, p: api.Paths{State: st}, o: Options{Role: RoleVPN, OnGeoIP: func(m bool) { ch <- m }}}
	s.rc = vpnRC(false, false, "")
	return s, filepath.Join(st, "geoip-ru.srs")
}

func TestGeoIPWrittenAndRendered(t *testing.T) {
	ch := make(chan bool, 4)
	s, path := geoBox(t, []byte("srs-data"), ch)
	s.ensureGeoIP()
	if b, _ := os.ReadFile(path); string(b) != "srs-data" {
		t.Fatalf("not written: %q", b)
	}
	// файл с другим содержимым перезаписывается
	_ = os.WriteFile(path, []byte("old"), 0o600)
	s.ensureGeoIP()
	if b, _ := os.ReadFile(path); string(b) != "srs-data" {
		t.Fatalf("sha differs, not rewritten: %q", b)
	}
	data, err := s.render(api.Effective{})
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Route struct {
			RuleSet []map[string]any `json:"rule_set"`
		} `json:"route"`
	}
	if json.Unmarshal(data, &v) != nil || len(v.Route.RuleSet) != 1 || v.Route.RuleSet[0]["tag"] != "geoip-ru" || !strings.Contains(string(data), "geoip-ru") {
		t.Fatalf("no geoip-ru rule_set: %s", data)
	}
	select {
	case m := <-ch:
		if m {
			t.Fatal("alert raised although file present")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}

func TestGeoIPMissingRaisesAlertEvent(t *testing.T) {
	ch := make(chan bool, 4)
	s, _ := geoBox(t, nil, ch) // сборка без вшитого списка и файла нет
	s.ensureGeoIP()
	if _, err := s.render(api.Effective{}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-ch:
		if !m {
			t.Fatal("expected missing=true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}
