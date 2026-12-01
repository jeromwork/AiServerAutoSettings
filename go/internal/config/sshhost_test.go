package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

func TestWriteSSHHost(t *testing.T) {
	home, user := t.TempDir(), t.TempDir()
	c := &api.Config{Servers: []api.Server{{Host: "h", Port: 22006, User: "user", HostKey: "ssh-ed25519 AAAA", Key: []byte("KEY")}},
		ServerSsh: &api.ServerSshCfg{Alias: "ra-eva", Port: 22222, User: "user"}}
	if err := os.MkdirAll(filepath.Join(user, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(user, ".ssh", "config")
	if err := os.WriteFile(cfg, []byte("# my\nHost x\n  User a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := WriteSSHHost(home, user, c)
	if err != nil || !ch {
		t.Fatalf("first: %v %v", ch, err)
	}
	text, _ := os.ReadFile(cfg)
	if !strings.HasPrefix(string(text), "Include remoteagents.conf\n# my\nHost x") {
		t.Fatalf("config: %q", text)
	}
	conf, _ := os.ReadFile(filepath.Join(user, ".ssh", "remoteagents.conf"))
	for _, w := range []string{"Host ra-eva", "Port 22222", "User user", "HostKeyAlias ra-eva", "StrictHostKeyChecking yes"} {
		if !strings.Contains(string(conf), w) {
			t.Fatalf("нет %q в %s", w, conf)
		}
	}
	kh, _ := os.ReadFile(filepath.Join(home, "ssh", "ra-eva", "known_hosts"))
	if string(kh) != "ra-eva ssh-ed25519 AAAA\n" {
		t.Fatalf("known_hosts: %q", kh)
	}
	ch, err = WriteSSHHost(home, user, c) // повтор: ничего не меняется
	if err != nil || ch {
		t.Fatalf("repeat: %v %v", ch, err)
	}
	if text2, _ := os.ReadFile(cfg); string(text2) != string(text) {
		t.Fatal("config изменён повтором")
	}
}

func TestParseServerSsh(t *testing.T) {
	p := api.NewPaths(t.TempDir())
	good := map[string]any{"serverSsh": map[string]any{"alias": "ra-eva", "port": 22222}}
	gen, err := Apply(p, sealedConfig(t, good), testPW, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = gen
	data, _ := os.ReadFile(filepath.Join(GenDir(p, gen), "active.json"))
	c, _, err := Open(data, testPW)
	if err != nil || c.ServerSsh == nil || c.ServerSsh.Alias != "ra-eva" || c.ServerSsh.Port != 22222 || c.ServerSsh.User == "" {
		t.Fatalf("serverSsh: err=%v cfg=%+v", err, c.ServerSsh)
	}
	found := false
	for _, f := range c.Forwards {
		found = found || (f.Listen == 22222 && f.ToHost == "127.0.0.1" && f.ToPort == 22)
	}
	if !found {
		t.Fatalf("serverSsh не добавил проброс: %+v", c.Forwards)
	}
	bad := map[string]any{"serverSsh": map[string]any{"alias": "Bad Alias", "port": 22222}}
	if _, err := Apply(api.NewPaths(t.TempDir()), sealedConfig(t, bad), testPW, nil); err == nil {
		t.Fatal("ожидалась ошибка схемы для alias")
	}
}
