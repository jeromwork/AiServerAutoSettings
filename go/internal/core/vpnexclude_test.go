package core

import (
	"context"
	"encoding/json"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

type nowSb struct {
	fvSb
	now string
	all []string
}

func (s *nowSb) Clash(_ context.Context, _, _ string, _, out any) error {
	b, _ := json.Marshal(map[string]any{"now": s.now, "all": s.all})
	return json.Unmarshal(b, out)
}

// Неверный выход: текущий мост vpn-out исключается и VPN перезапускается; число попыток ограничено, затем прежнее поведение.
func TestExcludeBridgeOnBadExit(t *testing.T) {
	sb := &nowSb{now: "a", all: []string{"a", "b", "c"}}
	sb.eff.VPN = true
	c := &core{log: &fake.Logger{}, plat: &fvPlat{}, vsb: sb, cfg: &api.Config{}}
	c.tun = &tunGuard{c: c, mode: "auto", vpnState: "up", lanState: "off", inst: "testinst"}
	g := c.tun
	ctx := context.Background()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.excludeBridgeLocked(ctx, "x") || sb.applied != 1 {
		t.Fatalf("первая попытка: applied=%d", sb.applied)
	}
	sb.now = "b"
	if !g.excludeBridgeLocked(ctx, "x") || len(g.excluded()) != 2 {
		t.Fatalf("вторая: %v", g.excluded())
	}
	sb.now = "c"
	if g.excludeBridgeLocked(ctx, "x") || sb.applied != 2 {
		t.Fatalf("третья не должна исключать последний мост: applied=%d", sb.applied)
	}
	if len(g.excluded()) != 0 {
		t.Fatalf("после исчерпания список сброшен: %v", g.excluded())
	}
}

// Смена сети сбрасывает исключённые мосты.
func TestExcludeResetOnNetChange(t *testing.T) {
	sb := &nowSb{now: "a", all: []string{"a", "b"}}
	sb.eff.VPN = true
	c := &core{log: &fake.Logger{}, plat: &fvPlat{}, vsb: sb, cfg: &api.Config{}}
	c.tun = &tunGuard{c: c, mode: "auto", vpnState: "up", lanState: "off", inst: "testinst"}
	g := c.tun
	g.mu.Lock()
	g.excludeBridgeLocked(context.Background(), "x")
	g.mu.Unlock()
	if len(g.excluded()) != 1 {
		t.Fatal("не исключён")
	}
	g.reconcile(context.Background(), "net-changed")
	if len(g.excluded()) != 0 {
		t.Fatalf("после смены сети: %v", g.excluded())
	}
}
