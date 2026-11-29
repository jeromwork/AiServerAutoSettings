package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

func TestErrLogRotation(t *testing.T) {
	dir := t.TempDir()
	l := &errLog{dir: dir, max: 200, keep: 3}
	for i := 0; i < 40; i++ {
		l.write("core", strings.Repeat("x", 50))
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 3 {
		t.Fatalf("файлов %d, ждали 3 (errors.log, .1, .2)", len(ents))
	}
	for _, e := range ents {
		if fi, _ := e.Info(); fi.Size() > 260 {
			t.Fatalf("%s: %d байт", e.Name(), fi.Size())
		}
	}
	// перезапуск (новый объект на тот же каталог) дописывает, а не очищает
	before, _ := os.ReadFile(filepath.Join(dir, "errors.log"))
	l2 := &errLog{dir: dir, max: 200, keep: 3}
	l2.write("vpn", "after restart")
	after, _ := os.ReadFile(filepath.Join(dir, "errors.log"))
	if len(after) <= len(before) && !strings.Contains(string(after), "after restart") {
		t.Fatal("запись потеряна")
	}
}

func TestErrorsMirroredAndSecretsMasked(t *testing.T) {
	p := api.NewPaths(t.TempDir())
	j, err := New(p, api.StreamCore, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	j.Secret("supersecretvalue")
	j.Info("fine")
	j.Warn("vpn.warn", "why", "supersecretvalue плохо")
	j.Error("channel.fail", "err", "dial supersecretvalue")
	b, _ := os.ReadFile(filepath.Join(p.Logs, "errors.log"))
	s := string(b)
	if strings.Contains(s, "supersecretvalue") || strings.Contains(s, "fine") ||
		!strings.Contains(s, "vpn.warn") || !strings.Contains(s, "channel.fail") || strings.Count(s, "\n") != 2 {
		t.Fatalf("errors.log:\n%s", s)
	}
}
