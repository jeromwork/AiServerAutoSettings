package core

import (
	"context"
	"io"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/forward"
)

type recLog struct {
	mu sync.Mutex
	ev []string
}

func (l *recLog) Info(e string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := e
	for i := 0; i+1 < len(kv); i += 2 {
		s += " " + kv[i].(string) + "=" + kv[i+1].(string)
	}
	l.ev = append(l.ev, s)
}
func (l *recLog) Warn(string, ...any)                  {}
func (l *recLog) Error(string, ...any)                 {}
func (l *recLog) With(string) api.Logger               { return l }
func (l *recLog) Secret(string)                        {}
func (l *recLog) Drops() int64                         { return 0 }
func (l *recLog) Writer(string, string) io.WriteCloser { return nil }
func (l *recLog) joined() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.ev, "|")
}

func TestLanWatchCedeRestoreApply(t *testing.T) {
	sub := []netip.Prefix{netip.MustParsePrefix("192.168.88.0/24")}
	var routes []forward.Route
	lg := &recLog{}
	applied := 0
	w := &lanWatch{log: lg, compute: func() ([]netip.Prefix, []forward.Ceded) {
		return forward.Decide(sub, routes, nil)
	}, apply: func(context.Context) { applied++ }}

	ctx := context.Background()
	w.check(ctx) // baseline
	if applied != 0 || lg.joined() != "" {
		t.Fatalf("baseline: applied=%d log=%q", applied, lg.joined())
	}
	w.check(ctx) // без изменений
	if applied != 0 {
		t.Fatal("лишний apply")
	}
	routes = []forward.Route{{Prefix: netip.MustParsePrefix("192.168.88.0/25"), Iface: "tun0"}}
	w.check(ctx)
	if applied != 1 || !strings.Contains(lg.joined(), "lan-ceded prefix=192.168.88.0/25 iface=tun0") {
		t.Fatalf("ceded: applied=%d log=%q", applied, lg.joined())
	}
	w.check(ctx) // то же — тишина
	if applied != 1 {
		t.Fatal("повторный apply при том же наборе")
	}
	routes = nil
	w.check(ctx)
	if applied != 2 || !strings.Contains(lg.joined(), "lan-restored prefix=192.168.88.0/25 iface=tun0") {
		t.Fatalf("restored: applied=%d log=%q", applied, lg.joined())
	}
}

func TestLanWatchRunDebouncedEvents(t *testing.T) {
	sub := []netip.Prefix{netip.MustParsePrefix("10.1.0.0/24")}
	var mu sync.Mutex
	var routes []forward.Route
	done := make(chan struct{}, 4)
	w := &lanWatch{log: &recLog{}, compute: func() ([]netip.Prefix, []forward.Ceded) {
		mu.Lock()
		defer mu.Unlock()
		return forward.Decide(sub, routes, nil)
	}, apply: func(context.Context) { done <- struct{}{} }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	raw := make(chan struct{}, 1)
	go w.run(ctx, debounce(ctx, raw, 30*time.Millisecond))
	time.Sleep(50 * time.Millisecond) // baseline
	mu.Lock()
	routes = []forward.Route{{Prefix: netip.MustParsePrefix("10.1.0.0/24"), Iface: "wg0"}}
	mu.Unlock()
	for i := 0; i < 5; i++ { // пачка событий — один пересчёт
		select {
		case raw <- struct{}{}:
		default:
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("apply не вызван")
	}
	select {
	case <-done:
		t.Fatal("apply вызван дважды")
	case <-time.After(150 * time.Millisecond):
	}
}
