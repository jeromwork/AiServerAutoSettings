package core

import (
	"context"
	"sync/atomic"
	"testing"

	"remoteagents/internal/cleanup"
)

// Чистка мёртвых адаптеров: один раз за жизнь ядра (фоном) и по ошибке открытия (каждый раз, синхронно).
func TestCleanDeadTunOnceAndOnFailure(t *testing.T) {
	var n atomic.Int32
	done := make(chan struct{}, 8)
	g := &tunGuard{c: &core{}, inst: "testinst", cleanFn: func(context.Context, []string) (cleanup.Report, error) {
		n.Add(1)
		done <- struct{}{}
		return cleanup.Report{}, nil
	}}
	g.cleanDeadTunOnce(context.Background())
	g.cleanDeadTunOnce(context.Background())
	<-done
	if n.Load() != 1 {
		t.Fatalf("первый подъём: вызовов %d, нужен 1", n.Load())
	}
	g.cleanDeadTun(context.Background(), "open-failed") // синхронно
	if n.Load() != 2 {
		t.Fatalf("по ошибке открытия: вызовов %d, нужно 2", n.Load())
	}
	g.cleanDeadTunOnce(context.Background())
	if n.Load() != 2 {
		t.Fatalf("повторный once запустил чистку: %d", n.Load())
	}
}
