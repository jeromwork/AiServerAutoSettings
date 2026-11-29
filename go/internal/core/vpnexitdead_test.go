package core

import (
	"context"
	"encoding/json"
	"remoteagents/internal/singbox"
	"strings"
	"testing"
	"time"

	"remoteagents/internal/api"
)

type stChan struct {
	api.Channel
	st string
}

func (s stChan) State() api.ChannelState { return api.ChannelState{State: s.st} }

// exitDeadCore: reach=true — канал up (109 жив), false — канал down.
func exitDeadCore(t *testing.T, lock bool, reach bool) (*core, *clashSb) {
	t.Helper()
	old, oldW := dialServer, vpnBridgeWait
	t.Cleanup(func() { dialServer, vpnBridgeWait = old, oldW })
	dialServer = func(context.Context, string) bool { return !reach } // TCP к узлам не должен влиять, пока канал есть
	state := "down"
	if reach {
		state = "up"
	}
	vpnBridgeWait = 100 * time.Millisecond
	c, _, pl := newFixBCore("")
	pl.exit = singbox.AdapterName("testinst", "vpn")
	sb := &clashSb{members: map[string]int{"a": 0, "b": 0}} // мосты не отвечают на пробу (выход мёртв)
	sb.eff.VPN = true
	c.vsb = sb
	c.ch = stChan{st: state}
	c.cfg = &api.Config{VPN: api.VPNCfg{LockExit: lock,
		Nodes: map[string]json.RawMessage{"n": json.RawMessage(`{"server":"203.0.113.7","server_port":443}`)}}}
	c.tun.vpnState = "up"
	return c, sb
}

// 109 отвечает, а проверка через мосты не проходит → отдельная причина «выход 104», мосты не исключаются; без галочки — как сбой сервера.
func TestProbeServerUpExitDead(t *testing.T) {
	c, sb := exitDeadCore(t, false, true)
	g := c.tun
	g.probe(context.Background())
	if !strings.Contains(g.vpnWhy, exitDeadWhy) || !g.exitDead.Load() || g.status()["cause"] != "exit104" {
		t.Fatalf("why=%q state=%s st=%v", g.vpnWhy, g.vpnState, g.status())
	}
	if len(g.excluded()) != 0 {
		t.Fatalf("мосты исключены: %v", g.excluded())
	}
	if g.vpnState != "error" {
		t.Fatalf("первый сбой — как при сбое сервера (error): %s", g.vpnState)
	}
	_ = sb
}

// Мосты/109 недоступны — прежняя причина без «выход 104».
func TestProbeServerDown(t *testing.T) {
	c, _ := exitDeadCore(t, false, false)
	g := c.tun
	g.probe(context.Background())
	if strings.Contains(g.vpnWhy, exitDeadWhy) || g.exitDead.Load() || g.vpnWhy == "" {
		t.Fatalf("why=%q", g.vpnWhy)
	}
	if _, ok := g.status()["cause"]; ok {
		t.Fatal("cause не должна быть")
	}
}

// С галочкой: отказ (б) → перекрытие, баннер «выход 104».
func TestExitDeadLockBanner(t *testing.T) {
	c, _ := exitDeadCore(t, true, true)
	g := c.tun
	g.probe(context.Background())
	b, _ := g.status()["banner"].(map[string]any)
	if g.vpnState != "blocked" || b["kind"] != BannerExitDeadBlocked || !strings.Contains(g.vpnWhy, exitDeadWhy) {
		t.Fatalf("state=%s why=%q banner=%v", g.vpnState, g.vpnWhy, b)
	}
	if VPNBannerText(BannerExitDeadDirect) == "" {
		t.Fatal("нет текста")
	}
}

// Первый ответивший мост — работа начинается сразу, мёртвый не задерживает.
func TestWaitBridgesFirstWins(t *testing.T) {
	defer func(a, b time.Duration) { vpnBridgeWait, vpnGroupWait = a, b }(vpnBridgeWait, vpnGroupWait)
	vpnBridgeWait, vpnGroupWait = 2*time.Second, 20*time.Millisecond
	c, _, _ := newFixBCore("")
	c.vsb = &clashSb{wait: true, members: nil}
	sb := &slowGroupSb{}
	c.vsb = sb
	t0 := time.Now()
	if why := c.tun.waitBridges(context.Background()); why != "" || time.Since(t0) > time.Second {
		t.Fatalf("why=%q за %v", why, time.Since(t0))
	}
}

type slowGroupSb struct{ clashSb }

func (s *slowGroupSb) Clash(ctx context.Context, m, path string, in, out any) error {
	if strings.HasPrefix(path, "/group/") {
		<-ctx.Done() // замер группы висит из-за мёртвого моста
		return ctx.Err()
	}
	s.clashSb.members = map[string]int{"a": 0, "b": 120}
	return s.clashSb.Clash(ctx, m, path, in, out)
}

func TestNodeAddrs(t *testing.T) {
	cfg := &api.Config{VPN: api.VPNCfg{Nodes: map[string]json.RawMessage{
		"a": json.RawMessage(`{"server":"1.2.3.4","server_port":8443}`), "b": json.RawMessage(`{"server":"1.2.3.4","server_port":8443}`),
		"c": json.RawMessage(`{"server":"x.example"}`), "d": json.RawMessage(`{}`)}}}
	got := nodeAddrs(cfg)
	if len(got) != 2 || got[0] != "1.2.3.4:8443" || got[1] != "x.example:443" {
		t.Fatalf("%v", got)
	}
}

// Канала нет совсем — запасной признак: TCP к узлам.
func TestServerReachableNoChannelFallsBackToNodes(t *testing.T) {
	c, _ := exitDeadCore(t, false, true)
	c.ch = nil
	dialServer = func(context.Context, string) bool { return true }
	if !c.tun.serverReachable(context.Background()) {
		t.Fatal("узел отвечает, канала нет — ожидался true")
	}
	dialServer = func(context.Context, string) bool { return false }
	if c.tun.serverReachable(context.Background()) {
		t.Fatal("узел молчит — ожидался false")
	}
}
