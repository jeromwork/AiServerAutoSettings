package channel

import (
	"testing"
	"time"

	"remoteagents/internal/api/fake"
)

func badChn() *chn {
	c := &chn{log: &fake.Logger{}, netWake: make(chan struct{}, 1), resEvent: make(chan struct{}, 1), ulEvent: make(chan struct{}, 1)}
	c.markBad("p")
	c.pinned = true
	return c
}

// Без событий метка пути и закрепление держатся сколько угодно.
func TestBadMarkHoldsWithoutEvents(t *testing.T) {
	c := badChn()
	time.Sleep(30 * time.Millisecond)
	if !c.isBad("p") || !c.pinned {
		t.Fatal("метка/закрепление исчезли без события")
	}
}

// Каждое событие снимает метку и закрепление.
func TestEventsClearBadMark(t *testing.T) {
	events := map[string]func(*chn){
		"NetChanged": func(c *chn) { c.started, c.cancel = true, func() {}; c.NetChanged() },
		"Resume":     func(c *chn) { c.Resume() },
		"Underlay":   func(c *chn) { c.Underlay() },
		"success":    func(c *chn) { c.clearBadPath("p") },
		"manual":     func(c *chn) { c.clearBadAll() },
	}
	for name, ev := range events {
		c := badChn()
		ev(c)
		if c.isBad("p") {
			t.Fatalf("%s: метка не снята", name)
		}
		if name != "success" && c.pinned {
			t.Fatalf("%s: закрепление не снято", name)
		}
	}
}

// Все хорошие пути упали — плохие входят в тот же круг гонки (после хороших), ждать не нужно.
func TestRaceOrderIncludesBadAfterGood(t *testing.T) {
	bad := func(n string) bool { return n == "a" }
	got := raceOrder([]string{"a", "b", "c"}, map[string]int{"a": 10, "b": 50, "c": 60}, bad, false, "")
	if len(got) != 3 || got[2] != "a" {
		t.Fatalf("плохой путь должен быть последним в том же круге: %v", got)
	}
}
