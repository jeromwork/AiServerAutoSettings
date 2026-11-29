package config

import "testing"

const fpOK = "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"

func lanWith(keys any) map[string]any {
	m := map[string]any{"name": "c", "host": "h.example", "testHost": "10.0.0.1", "testPort": 22}
	if keys != nil {
		m["testHostKeys"] = keys
	}
	return map[string]any{"lan": []any{m}}
}

func TestTestHostKeysParsed(t *testing.T) {
	cfg, err := Check(sealedConfig(t, lanWith([]any{fpOK})), testPW)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.LAN) != 1 || len(cfg.LAN[0].TestHostKeys) != 1 || cfg.LAN[0].TestHostKeys[0] != fpOK {
		t.Fatalf("%+v", cfg.LAN)
	}
	if cfg, err = Check(sealedConfig(t, lanWith(nil)), testPW); err != nil || len(cfg.LAN[0].TestHostKeys) != 0 {
		t.Fatalf("без ключей: %v", err)
	}
}

func TestTestHostKeysRejectsBad(t *testing.T) {
	for _, bad := range []any{"SHA256:x", []any{"MD5:aa"}, []any{fpOK, 5.0}, []any{"SHA256:short"}} {
		if _, err := Check(sealedConfig(t, lanWith(bad)), testPW); err == nil {
			t.Errorf("принят %v", bad)
		}
	}
}
