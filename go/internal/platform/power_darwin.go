//go:build darwin

package platform

import "context"

// WatchPower на macOS: уведомления IOKit (IORegisterForSystemPower) требуют cgo, а сборка идёт без cgo; подходящего
// событийного потока без IOKit нет (`pmset -g log` — статичный дамп, часовой сдвиг — таймер). Поэтому честная заглушка:
// канал молчит до ctx.Done. Пробуждение на macOS всё равно виден как смена сети (WatchNet по AF_ROUTE) → Underlay канала.
func WatchPower(ctx context.Context) <-chan PowerEvent {
	out := make(chan PowerEvent)
	go func() { <-ctx.Done(); close(out) }()
	return out
}
