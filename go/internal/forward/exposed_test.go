package forward

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

var (
	srvA = api.Server{Host: "a.example", Port: 22, HostKey: "ka"}
	srvB = api.Server{Host: "b.example", Port: 22, HostKey: "kb"}
)

func newExpFw(t *testing.T, dir string, srv api.Server) *Forwarder {
	t.Helper()
	cfg := &api.Config{Servers: []api.Server{srv}}
	fw, err := New(cfg, &upChannel{}, api.NewPaths(dir), &fake.Logger{}, fake.NewTraces("t-12345678"), api.Mode{Safe: true})
	if err != nil {
		t.Fatal(err)
	}
	return fw.(*Forwarder)
}

func portListens(p int) bool {
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func TestExposedMigration(t *testing.T) {
	dir := t.TempDir()
	st := api.NewPaths(dir).State
	_ = os.MkdirAll(st, 0700)
	if err := os.WriteFile(filepath.Join(st, "exposed.json"), []byte(`[{"Name":"web","ServerPort":80,"PCPort":18080}]`), 0600); err != nil {
		t.Fatal(err)
	}
	f := newExpFw(t, dir, srvA)
	if _, err := os.Stat(filepath.Join(st, "exposed.json")); err == nil {
		t.Fatal("старый файл остался")
	}
	if _, err := os.Stat(filepath.Join(st, "exposed."+api.ServerID(srvA)+".json")); err != nil {
		t.Fatal(err)
	}
	if len(f.exposed) != 1 || f.exposed["web"].PCPort != 18080 {
		t.Fatalf("не загружено: %+v", f.exposed)
	}
}

func TestExposedSwitchServer(t *testing.T) {
	dir := t.TempDir()
	st := api.NewPaths(dir).State
	f := newExpFw(t, dir, srvA)
	defer f.Stop(t.Context())
	pa := freePort(t)
	if _, err := f.Expose("a1", 8001, pa); err != nil {
		t.Fatal(err)
	}
	f.restoreExposed() // фиксирует boundSid
	if !portListens(pa) {
		t.Fatal("слушатель A не поднят")
	}

	f.SetServer(srvB)
	f.restoreExposed()
	if portListens(pa) {
		t.Fatal("слушатель A не снят при смене сервера")
	}
	if len(f.exposed) != 0 {
		t.Fatalf("записи A в памяти B: %+v", f.exposed)
	}
	if _, err := os.Stat(filepath.Join(st, "exposed."+api.ServerID(srvA)+".json")); err != nil {
		t.Fatal("файл A удалён")
	}

	// pcPort A занят для B: не дублируется
	got, err := f.Expose("b1", 8002, pa)
	if err != nil {
		t.Fatal(err)
	}
	if got.PCPort == pa {
		t.Fatalf("pcPort %d продублирован между серверами", pa)
	}

	// возврат на A поднимает его записи и снимает B
	f.SetServer(srvA)
	f.restoreExposed()
	if portListens(got.PCPort) {
		t.Fatal("слушатель B не снят")
	}
	if !portListens(pa) {
		t.Fatal("записи A не подняты при возврате")
	}
}
