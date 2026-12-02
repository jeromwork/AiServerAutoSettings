package channel

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"remoteagents/internal/api/fake"
)

// 10 путей к одному sshd: одновременно открытых неаутентифицированных TCP не больше raceHandshakeK.
func TestProbeStormTCPBoundedByGate(t *testing.T) {
	old := raceHandshakeCap
	raceHandshakeCap = 100 * time.Millisecond
	defer func() { raceHandshakeCap = old }()
	good := newSigner(t)
	var cur, max int32
	sb := &raceSB{paddr: map[string]string{}}
	for i := 0; i < 10; i++ {
		n := "p" + string(rune('a'+i))
		sb.paddr[n] = countListener(t, &cur, &max)
		sb.names = append(sb.names, n)
	}
	c := newRaceChan(t, sb, good)
	g := newHSGate(raceHandshakeK)
	done := make(chan struct{}, len(sb.names))
	for i, n := range sb.names {
		go func(i int, n string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, _ = c.dialPathG(ctx, sb, n, g, i)
			done <- struct{}{}
		}(i, n)
	}
	for range sb.names {
		<-done
	}
	if m := atomic.LoadInt32(&max); m == 0 || m > int32(raceHandshakeK) {
		t.Fatalf("одновременных TCP %d, максимум %d", m, raceHandshakeK)
	}
}

// Идёт гонка — замер не стартует (событие остаётся), после гонки стартует один раз; повтор схлопывается.
func TestMeasureWaitsForRaceAndCollapses(t *testing.T) {
	var calls int32
	release := make(chan struct{})
	c := &chn{log: &fake.Logger{}, measureFn: func([]string) map[string]int {
		atomic.AddInt32(&calls, 1)
		<-release
		return nil
	}}
	atomic.StoreInt32(&c.racing, 1)
	c.startMeasure([]string{"a"})
	time.Sleep(50 * time.Millisecond)
	if atomic.LoadInt32(&calls) != 0 || !c.takeWantMeasure(false) {
		t.Fatal("замер стартовал во время гонки или событие потеряно")
	}
	atomic.StoreInt32(&c.racing, 0)
	c.startMeasure([]string{"a"})
	c.startMeasure([]string{"a"}) // идущий замер схлопывает повтор
	time.Sleep(50 * time.Millisecond)
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("замеров %d, нужен 1", n)
	}
	close(release)
}

// serverBusy: отказ TCP не повторяется — одна попытка.
func TestBusyNoTCPRetry(t *testing.T) {
	good := newSigner(t)
	sb := &raceSB{paddr: map[string]string{"x": deadAddr(t)}}
	sb.names = []string{"x"}
	c := newRaceChan(t, sb, good)
	c.setBusy(true)
	_, _, err := c.dialPathG(context.Background(), sb, "x", nil, 0)
	if n := atomic.LoadInt32(&sb.calls); err == nil || n != 1 {
		t.Fatalf("попыток %d, err %v", n, err)
	}
}
