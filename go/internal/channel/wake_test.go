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

// Остановка своего VPN при идущей попытке подключения: попытка не обрывается (в отличие от Underlay -> NetChanged).
func TestUnderlayOwnDoesNotAbortConnecting(t *testing.T) {
	c := newWakeChn()
	cancelled := false
	c.started, c.cancel, c.sessCancel = true, func() {}, func() { cancelled = true }
	c.st.State = "connecting"
	c.UnderlayOwn()
	if cancelled || c.netPending {
		t.Fatalf("идущая попытка оборвана: cancelled=%v netPending=%v", cancelled, c.netPending)
	}
	c.Underlay() // контроль: обычный Underlay при не-up обрывает
	if !cancelled || !c.netPending {
		t.Fatal("контроль: Underlay должен обрывать попытку")
	}
}
