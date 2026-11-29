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
	s := &box{log: &fake.Logger{}, p: api.Paths{State: st}, o: Options{Role: RoleVPN, OnGeoIP: func(m []string) { ch <- len(m) > 0 }}}
	s.rc = vpnRC(false, false, "")
	return s, filepath.Join(st, "geoip-ru-embedded.srs")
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

func renderSets(t *testing.T, s *box) (tags []string, raw string) {
	t.Helper()
	data, err := s.render(api.Effective{})
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Route struct {
			RuleSet []map[string]any `json:"rule_set"`
		} `json:"route"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	for _, r := range v.Route.RuleSet {
		tags = append(tags, r["tag"].(string))
	}
	return tags, string(data)
}

func wantMissing(t *testing.T, ch chan []string, want string) {
	t.Helper()
	select {
	case m := <-ch:
		if strings.Join(m, ",") != want {
			t.Fatalf("missing=%v want %q", m, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}

func listBox(t *testing.T, names ...string) (*box, chan []string) {
	t.Helper()
	ch := make(chan []string, 4)
	st := t.TempDir()
	s := &box{log: &fake.Logger{}, p: api.Paths{State: st}, o: Options{Role: RoleVPN, OnGeoIP: func(m []string) { ch <- m }}}
	s.rc = vpnRC(false, false, "")
	var raw []map[string]any
	for _, n := range names {
		s.rc.Cfg.VPN.Direct.Lists = append(s.rc.Cfg.VPN.Direct.Lists, api.GeoIPList{Name: n, SHA256: strings.Repeat("a", 64)})
		raw = append(raw, map[string]any{"name": n})
	}
	b, _ := json.Marshal(map[string]any{"lists": raw})
	s.rc.Cfg.VPN.Direct.GeoIP = b
	return s, ch
}

func TestGeoIPSeveralListsRendered(t *testing.T) {
	s, ch := listBox(t, "ru", "by")
	_ = os.WriteFile(filepath.Join(s.p.State, "geoip-ru.srs"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(s.p.State, "geoip-by.srs"), []byte("y"), 0o600)
	tags, raw := renderSets(t, s)
	if strings.Join(tags, ",") != "geoip-ru,geoip-by" || !strings.Contains(raw, `"rule_set":["geoip-ru","geoip-by"]`) {
		t.Fatalf("tags=%v raw=%s", tags, raw)
	}
	wantMissing(t, ch, "")
}

func TestGeoIPConfigListMissingFallsBackToEmbedded(t *testing.T) {
	s, ch := listBox(t, "ru", "by")
	_ = os.WriteFile(filepath.Join(s.p.State, "geoip-ru-embedded.srs"), []byte("emb"), 0o600)
	tags, _ := renderSets(t, s)
	// ru — вшитая копия вместо ничего (но тревога), by нет файла — не рендерится (sing-box check упал бы)
	if strings.Join(tags, ",") != "geoip-ru" {
		t.Fatalf("tags=%v", tags)
	}
	wantMissing(t, ch, "ru,by")
	// файл by получен, ru из конфига получен: тревога снимается при следующем рендере
	_ = os.WriteFile(filepath.Join(s.p.State, "geoip-ru.srs"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(s.p.State, "geoip-by.srs"), []byte("y"), 0o600)
	renderSets(t, s)
	wantMissing(t, ch, "")
}
