package supervise

import (
	"os"

	"remoteagents/internal/api"
)

// HasConfig — есть ли в каталоге конфигов что-то, кроме switch.json.
func HasConfig(p api.Paths) bool {
	ents, err := os.ReadDir(p.Config)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if e.Name() != "switch.json" {
			return true
		}
	}
	return false
}

// ResolveAutoSafe — решение на каждом запуске ядра: авто-safe (из-за отсутствия конфига) снимается,
// когда конфиг появился; явный safe (флаг) остаётся.
func ResolveAutoSafe(p api.Paths, m api.Mode) api.Mode {
	if m.AutoSafe && HasConfig(p) {
		m.Safe, m.AutoSafe = false, false
	}
	return m
}
