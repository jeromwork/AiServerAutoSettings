package channel

import (
	"context"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

func newPowerChn() *chn {
	return &chn{log: &fake.Logger{}, kick: make(chan struct{}, 1), demand: make(chan struct{}, 1), wake: make(chan struct{}, 1),
		netWake: make(chan struct{}, 1), ulEvent: make(chan struct{}, 1), resEvent: make(chan struct{}, 1)}
}

// Потеря keepalive между Suspend и подтверждением связи не метит путь плохим и не копится в счётчике.
func TestPowerGuardIgnoresKeepaliveLossAndBadMark(t *testing.T) {
	c := newPowerChn()
	c.Suspend()
	now := time.Now()
	for i := 0; i < 3; i++ { // короткий uptime и повторы — без сна путь стал бы плохим
		if c.noteKeepaliveLoss("p", time.Second, now) {
			t.Fatal("потеря во сне пометила путь плохим")
		}
	}
	c.markBad("p", badAfterFailTTL)
	if now.Before(c.badUntil["p"]) || len(c.losses["p"]) != 0 {
		t.Fatal("путь помечен/потери записаны во время сна")
	}
	c.set("up", "p", "", true) // связь подтверждена — охрана снята
	if !c.noteKeepaliveLoss("p", time.Second, now) {
		t.Fatal("после подтверждения связи потери снова учитываются")
	}
}

// Resume без сессии будит паузу между кругами и просит новый круг без паузы.
func TestResumeWakesPause(t *testing.T) {
	c := newPowerChn()
	c.started, c.cancel = true, func() {}
	c.st = api.ChannelState{State: "down"}
	done := make(chan bool, 1)
	go func() { done <- c.waitEvent(context.Background()) }()
	time.Sleep(30 * time.Millisecond)
	c.Suspend()
	c.Resume()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("ожидание отменено")
		}
	case <-time.After(time.Second):
		t.Fatal("Resume не разбудил паузу")
	}
	if !c.netPending {
		t.Fatal("нет запроса нового круга")
	}
}

// Resume при живой сессии — немедленная проверка; мёртвая сессия уходит в обычную проверку пути, охрана остаётся.
func TestResumeUpVerifiesImmediately(t *testing.T) {
	c := newPowerChn()
	c.started, c.cancel = true, func() {}
	c.st = api.ChannelState{State: "up", Path: "p"}
	c.Suspend()
	c.Resume()
	select {
	case <-c.resEvent:
	default:
		t.Fatal("Resume не запросил проверку живости")
	}
	c.resumeVerify(context.Background()) // client == nil → сессия мертва
	select {
	case <-c.ulEvent:
	default:
		t.Fatal("мёртвая сессия не передана в underlay-verify")
	}
	if !c.powerGuard {
		t.Fatal("охрана снята до подъёма новой сессии")
	}
}
