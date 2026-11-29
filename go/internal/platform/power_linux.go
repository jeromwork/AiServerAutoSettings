//go:build linux

package platform

import (
	"context"

	"github.com/godbus/dbus/v5"
)

// WatchPower — сигнал logind PrepareForSleep(bool) по системной шине D-Bus (true — уходим в сон, false — проснулись).
// Без опроса; нет шины/logind (контейнер, сервер) — канал просто молчит до ctx.Done.
func WatchPower(ctx context.Context) <-chan PowerEvent {
	out := make(chan PowerEvent, 8)
	conn, err := dbus.ConnectSystemBus()
	if err == nil {
		err = conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.login1.Manager"), dbus.WithMatchMember("PrepareForSleep"))
		if err != nil {
			_ = conn.Close()
		}
	}
	if err != nil {
		go func() { <-ctx.Done(); close(out) }()
		return out
	}
	sig := make(chan *dbus.Signal, 8)
	conn.Signal(sig)
	go func() {
		defer close(out)
		defer conn.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case s, ok := <-sig:
				if !ok {
					return
				}
				if e, ok := parsePrepareForSleep(s); ok {
					select {
					case out <- e:
					default:
					}
				}
			}
		}
	}()
	return out
}

func parsePrepareForSleep(s *dbus.Signal) (PowerEvent, bool) {
	if s == nil || s.Name != "org.freedesktop.login1.Manager.PrepareForSleep" || len(s.Body) < 1 {
		return 0, false
	}
	b, ok := s.Body[0].(bool)
	if !ok {
		return 0, false
	}
	if b {
		return PowerSuspend, true
	}
	return PowerResume, true
}
