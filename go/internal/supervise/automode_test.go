package supervise

import (
	"os"
	"path/filepath"
	"testing"

	"remoteagents/internal/api"
)

func TestResolveAutoSafe(t *testing.T) {
	p := api.NewPaths(t.TempDir())
	auto := api.Mode{Safe: true, AutoSafe: true}
	explicit := api.Mode{Safe: true}

	if got := ResolveAutoSafe(p, auto); !got.Safe || !got.AutoSafe {
		t.Fatalf("без конфига авто-safe остаётся: %+v", got)
	}
	if err := os.MkdirAll(p.Config, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(p.Config, "switch.json"), []byte("{}"), 0o600)
	if got := ResolveAutoSafe(p, auto); !got.Safe {
		t.Fatalf("switch.json — не конфиг: %+v", got)
	}
	os.WriteFile(filepath.Join(p.Config, "config.json"), []byte("{}"), 0o600)
	if got := ResolveAutoSafe(p, auto); got.Safe || got.AutoSafe {
		t.Fatalf("конфиг появился — ядро без --safe: %+v", got)
	}
	if got := ResolveAutoSafe(p, explicit); !got.Safe {
		t.Fatalf("явный --safe сохраняется: %+v", got)
	}
}
