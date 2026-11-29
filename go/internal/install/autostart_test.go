package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

func TestDecide(t *testing.T) {
	cases := []struct {
		want, exists bool
		cur, des     string
		act          Action
	}{
		{true, false, "", "x", ActCreate},
		{true, true, "x", "x", ActNothing},
		{true, true, "old", "x", ActUpdate},
		{true, true, "", "x", ActUpdate},
		{false, true, "x", "x", ActRemove},
		{false, false, "", "x", ActNothing},
	}
	for i, c := range cases {
		if got := Decide(c.want, c.exists, c.cur, c.des); got != c.act {
			t.Errorf("%d: %v != %v", i, got, c.act)
		}
	}
}

func TestPrefDefaultOn(t *testing.T) {
	p := api.NewPaths(t.TempDir())
	if !Wanted(p) {
		t.Fatal("по умолчанию должно быть включено")
	}
	if err := SetPref(p, false); err != nil || Wanted(p) {
		t.Fatalf("off: %v", err)
	}
	if err := SetPref(p, true); err != nil || !Wanted(p) {
		t.Fatalf("on: %v", err)
	}
}

func TestReconcile(t *testing.T) {
	dir := t.TempDir()
	spec := api.AutostartSpec{Kind: "systemd", Path: filepath.Join(dir, "sub", "u.service"), Content: "A",
		Reload: []string{"reload"}, Install: []string{"enable"}, Disable: []string{"disable"}, Remove: []string{"remove"}}
	var calls []string
	ops := sysOps{run: func(a []string) error { calls = append(calls, strings.Join(a, " ")); return nil }, canReg: func() bool { return true }}

	if act, err := reconcile(ops, spec, true, nil); err != nil || act != ActCreate {
		t.Fatalf("create: %v %v", act, err)
	}
	if b, _ := os.ReadFile(spec.Path); string(b) != "A" || strings.Join(calls, ",") != "reload,enable" {
		t.Fatalf("после create: %q %v", b, calls)
	}
	calls = nil
	if act, _ := reconcile(ops, spec, true, nil); act != ActNothing || len(calls) != 0 {
		t.Fatalf("повтор: %v %v", act, calls)
	}
	spec.Content = "B" // путь к exe изменился
	if act, err := reconcile(ops, spec, true, nil); err != nil || act != ActUpdate {
		t.Fatalf("update: %v %v", act, err)
	}
	if b, _ := os.ReadFile(spec.Path); string(b) != "B" {
		t.Fatalf("не обновлён: %q", b)
	}
	calls = nil
	if act, err := reconcile(ops, spec, false, nil); err != nil || act != ActRemove {
		t.Fatalf("remove: %v %v", act, err)
	}
	if _, err := os.Stat(spec.Path); !os.IsNotExist(err) || calls[0] != "disable" {
		t.Fatalf("не снят: %v %v", err, calls)
	}
	if act, _ := reconcile(ops, spec, false, nil); act != ActNothing {
		t.Fatalf("повторное снятие: %v", act)
	}
}

func TestReconcileNeedsPrivilege(t *testing.T) {
	spec := api.AutostartSpec{Path: filepath.Join(t.TempDir(), "u"), Content: "A", Install: []string{"enable"}}
	ops := sysOps{run: func([]string) error { t.Fatal("не должно быть вызовов"); return nil }, canReg: func() bool { return false }}
	if _, err := reconcile(ops, spec, true, nil); err == nil {
		t.Fatal("ожидалась ошибка прав")
	}
	if _, err := os.Stat(spec.Path); err == nil {
		t.Fatal("файл записан без прав")
	}
}

func TestReconcileWindowsQuery(t *testing.T) {
	spec := api.AutostartSpec{Path: filepath.Join(t.TempDir(), "t.xml"), Content: "X", Query: []string{"q"}, Install: []string{"create"}, Remove: []string{"del"}, Disable: []string{"dis"}}
	registered := false
	var calls []string
	ops := sysOps{canReg: func() bool { return true }, run: func(a []string) error {
		calls = append(calls, a[0])
		switch a[0] {
		case "q":
			if !registered {
				return os.ErrNotExist
			}
		case "create":
			registered = true
		case "del":
			registered = false
		}
		return nil
	}}
	if act, _ := reconcile(ops, spec, true, nil); act != ActCreate {
		t.Fatal(act)
	}
	if act, _ := reconcile(ops, spec, true, nil); act != ActNothing {
		t.Fatal(act)
	}
	if act, _ := reconcile(ops, spec, false, nil); act != ActRemove || registered {
		t.Fatalf("%v %v %v", act, registered, calls)
	}
}

func TestReconcileReplacesForeignTask(t *testing.T) {
	dir := t.TempDir()
	spec := api.AutostartSpec{Kind: "schtasks", Path: filepath.Join(dir, "t.xml"), Content: "X", Query: []string{"q"}, Install: []string{"create"},
		Export: []string{"export"}, Matches: func(s string) bool { return s == "good" },
		Stale: [][]string{{"del-old"}}}
	// файл-запись совпадает с нужным, но реальная задача в ОС — ручная (батарея, 72 ч)
	if err := os.WriteFile(spec.Path, specBytes(spec), 0644); err != nil {
		t.Fatal(err)
	}
	exported := "manual"
	var calls []string
	ops := sysOps{canReg: func() bool { return true },
		run: func(a []string) error {
			calls = append(calls, a[0])
			if a[0] == "create" {
				exported = "good"
			}
			return nil
		},
		out: func([]string) (string, error) { return exported, nil }}
	if act, err := reconcile(ops, spec, true, nil); err != nil || act != ActUpdate {
		t.Fatalf("ручная задача должна быть заменена: %v %v", act, err)
	}
	if strings.Join(calls, ",") != "q,del-old,create" {
		t.Fatalf("вызовы: %v", calls)
	}
	if act, _ := reconcile(ops, spec, true, nil); act != ActNothing {
		t.Fatalf("после замены ничего не делать: %v", act)
	}
}
