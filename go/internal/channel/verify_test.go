package channel

import (
	"context"
	"testing"
	"time"
)

func runVerify(t *testing.T, alive, probe bool) (handover bool) {
	c := newPowerChn()
	c.handover = make(chan struct{}, 1)
	c.set("up", "p", "", true)
	c.aliveFn = func(context.Context) bool { return alive }
	c.probeFn = func(context.Context) bool { return probe }
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c.ulEvent <- struct{}{}
	c.verifyOnce(ctx)
	select {
	case <-c.handover:
		return true
	default:
		return false
	}
}

// Подложка сменилась, проба пути не готова, но сессия жива — handover не нужен.
func TestUnderlayProbeFailSessionAliveNoHandover(t *testing.T) {
	if runVerify(t, true, false) {
		t.Fatal("handover при живой сессии")
	}
}

// Сессия мертва и путь готов — handover.
func TestUnderlaySessionDeadHandover(t *testing.T) {
	if !runVerify(t, false, true) {
		t.Fatal("нет handover при мёртвой сессии")
	}
}
