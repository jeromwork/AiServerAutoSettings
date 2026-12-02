package disk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

var chan22010 = json.RawMessage(`{"inbounds":[{"tag":"sync","override_port":22010}]}`)

func wr(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveLegacyOtherServer(t *testing.T) {
	root, base := t.TempDir(), filepath.Join(t.TempDir(), "Disk")
	wr(t, filepath.Join(root, "server.json"), `{"deviceId":"X","listen":22001}`)
	wr(t, filepath.Join(root, "join.json"), `{"stage":"done"}`)
	c := Resolve(Config{Home: root, Base: base}, "", "aaa", "vps one", chan22010)
	if c.Home != filepath.Join(root, "servers", "aaa") || c.Base != base+"-vps_one" || c.SID != "aaa" {
		t.Fatalf("%+v", c)
	}
	if !needJoinSID(c.Home, "aaa") {
		t.Fatal("нужен Join в servers/<sid>")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "server.json")); string(b) != `{"deviceId":"X","listen":22001}` {
		t.Fatalf("старый каталог изменён: %s", b)
	}
}

func TestResolveSameSID(t *testing.T) {
	root := t.TempDir()
	wr(t, filepath.Join(root, "server.json"), `{"deviceId":"X","listen":22010,"sid":"aaa"}`)
	wr(t, filepath.Join(root, "join.json"), `{"stage":"done","sid":"aaa"}`)
	c := Resolve(Config{Home: root}, "", "aaa", "n", chan22010)
	if c.Home != root || c.Base != "" || needJoinSID(c.Home, "aaa") {
		t.Fatalf("%+v", c)
	}
	// другой sid при том же корне — уходит в servers
	if c2 := Resolve(Config{Home: root}, "", "bbb", "n", chan22010); c2.Home != filepath.Join(root, "servers", "bbb") {
		t.Fatalf("%+v", c2)
	}
}

func TestResolveLegacyAdoptedByPort(t *testing.T) {
	root := t.TempDir()
	wr(t, filepath.Join(root, "server.json"), `{"deviceId":"X","listen":22010}`)
	wr(t, filepath.Join(root, "join.json"), `{"stage":"done"}`)
	c := Resolve(Config{Home: root}, "", "aaa", "n", chan22010)
	if c.Home != root || needJoinSID(root, "aaa") {
		t.Fatalf("%+v", c)
	}
}

func TestResolveFreshAndMarker(t *testing.T) {
	root, base := t.TempDir(), filepath.Join(t.TempDir(), "Disk")
	if c := Resolve(Config{Home: root, Base: base}, "", "aaa", "n", nil); c.Home != root || c.Base != base {
		t.Fatalf("%+v", c)
	}
	if err := ClaimFolder(base, "zzz"); err != nil {
		t.Fatal(err)
	}
	c := Resolve(Config{Home: root, Base: base}, "", "aaa", "n", nil)
	if c.Base != base+"-aaa" {
		t.Fatalf("чужой маркер: %s", c.Base)
	}
	if err := ClaimFolder(c.Base, "aaa"); err != nil || readMarker(c.Base) != "aaa" {
		t.Fatal("маркер")
	}
	if c2 := Resolve(Config{Home: root, Base: base}, "", "aaa", "n", nil); c2.Base != base+"-aaa" {
		t.Fatalf("повтор: %s", c2.Base)
	}
}
