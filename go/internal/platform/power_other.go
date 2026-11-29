//go:build !windows && !linux && !darwin

package platform

import "context"

// WatchPower: событий питания на этой платформе нет.
func WatchPower(ctx context.Context) <-chan PowerEvent {
	out := make(chan PowerEvent)
	go func() { <-ctx.Done(); close(out) }()
	return out
}
