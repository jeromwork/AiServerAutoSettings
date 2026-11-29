//go:build !windows

package supervise

import (
	"context"
	"testing"
	"time"

	"remoteagents/internal/api/fake"
)

func (r *rig) slotsFor(cur, lastGood string) *slots {
	r.t.Helper()
	return &slots{
		slotState: slotState{Schema: 1, Current: cur, LastGood: lastGood, EmbeddedSeen: "3.0.1"},
		p:         r.p, embedded: "3.0.1", self: r.self,
	}
}

// Подтверждённая версия никогда не останавливается: пауза растёт, good сбрасывает серию, откат не объявляется.
func TestGoodVersionCrashesNeverStop(t *testing.T) {
	r := newRig(t, 1)
	s := r.slotsFor("3.0.1", "3.0.1")
	s.RollbackReason = "stale"
	want := []time.Duration{0, time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, w := range want {
		if err := s.transition(context.Background(), 1, false, false, "version 3.0.1 crashed"); err != nil {
			t.Fatal(err)
		}
		if s.Stopped != "" || s.Current != "3.0.1" || s.Bad != "" {
			t.Fatalf("crash %d: state %+v", i+1, s.slotState)
		}
		if s.RollbackReason != "" {
			t.Fatalf("crash %d: rollbackReason %q при перезапуске той же версии", i+1, s.RollbackReason)
		}
		if got := restartPause(s.FailsGood + s.FailsBoot); got != w {
			t.Fatalf("crash %d: pause %v, want %v", i+1, got, w)
		}
	}
	if s.Restarts != len(want) || s.LastCrash == "" {
		t.Fatalf("журнал падений: %+v", s.slotState)
	}
	s.markGood()
	if restartPause(s.FailsGood+s.FailsBoot) != 0 || s.FailsGood != 0 {
		t.Fatalf("good не сбросил серию: %+v", s.slotState)
	}
}

// Единственная версия (embedded без lastGood) тоже не останавливается.
func TestEmbeddedOnlyCrashesNeverStop(t *testing.T) {
	r := newRig(t, 1)
	s := r.slotsFor("3.0.1", "")
	for i := 0; i < 6; i++ {
		if err := s.transition(context.Background(), 1, false, false, "crashed"); err != nil {
			t.Fatal(err)
		}
	}
	if s.Stopped != "" || s.Current != "3.0.1" || s.RollbackReason != "" || s.FailsBoot != 6 {
		t.Fatalf("state %+v", s.slotState)
	}
}

// Неподтверждённая версия по падению откатывается, причина фиксируется.
func TestProbationCrashRollsBack(t *testing.T) {
	r := newRig(t, 1)
	r.slot("3.0.2", 1, "  exit 1")
	r.slot("3.0.0", 1, "  exit 0")
	s := r.slotsFor("3.0.2", "3.0.0")
	if err := s.transition(context.Background(), 1, false, false, "3.0.2 crashed"); err != nil {
		t.Fatal(err)
	}
	if s.Current != "3.0.0" || s.Bad != "3.0.2" || s.RollbackReason != "3.0.2 crashed" || s.Stopped != "" {
		t.Fatalf("state %+v", s.slotState)
	}
}

func TestPauseBeforeRestartCancel(t *testing.T) {
	r := newRig(t, 1)
	s := r.slotsFor("3.0.1", "3.0.1")
	s.FailsGood = 6
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if pauseBeforeRestart(ctx, s, &fake.Logger{}) {
		t.Fatal("отменённый ctx должен прервать паузу")
	}
}
