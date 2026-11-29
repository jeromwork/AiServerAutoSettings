package channel

import (
	"context"
	"testing"
	"time"

	"remoteagents/internal/api/fake"
)

func newWakeChn() *chn {
	return &chn{log: &fake.Logger{}, kick: make(chan struct{}, 1), demand: make(chan struct{}, 1),
		wake: make(chan struct{}, 1), netWake: make(chan struct{}, 1)}
}

// (а) канал после лимита неудач ждёт событие; sing-box Ready/получен будит новую попытку.
func TestWakeEndsWaitAfterFailLimit(t *testing.T) {
	c := newWakeChn()
	done := make(chan bool, 1)
	go func() { done <- c.waitEvent(context.Background()) }()
	select {
	case <-done:
		t.Fatal("ожидание кончилось без события")
	case <-time.After(50 * time.Millisecond):
	}
	c.Wake("singbox-ready")
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("ожидание отменено")
		}
	case <-time.After(time.Second):
		t.Fatal("Wake не разбудил ожидание")
	}
}

// Wake, пришедший до ожидания (во время кругов), не теряется.
func TestWakeBeforeWaitIsKept(t *testing.T) {
	c := newWakeChn()
	c.Wake("singbox-binary")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !c.waitEvent(ctx) {
		t.Fatal("ранний Wake потерян")
	}
}
