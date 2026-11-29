package core

import (
	"context"
	"errors"
	"remoteagents/internal/singbox"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
	"remoteagents/internal/cleanup"
)

// Сбои подъёма TUN при старте ядра/handover (VPN ни разу не поднимался) не стирают сохранённый режим.
func TestStartFailuresDoNotPersistOff(t *testing.T) {
	c, _ := liveCore(t, map[string]any{"mode": "auto"})
	g := c.tun
	for i := 0; i < 3; i++ {
		g.mu.Lock()
		g.failLocked(context.Background(), "x")
		g.mu.Unlock()
		g.onTunCrash(context.Background(), api.Effective{VPN: true})
	}
	c.persistWG.Wait()
	if savedVPN(t, c).VPN.Mode != "auto" {
		t.Fatalf("режим стёрт сбоями при старте: %s", savedVPN(t, c).VPN.Mode)
	}
}

// Команда /vpn auto сохраняется в конфиг: после установки версии/перезапуска режим тот же.
func TestVPNCommandPersistsAuto(t *testing.T) {
	c, _ := liveCore(t, map[string]any{"mode": "off"})
	if err := c.VPN("auto"); err != nil {
		t.Fatal(err)
	}
	c.persistWG.Wait()
	if savedVPN(t, c).VPN.Mode != "auto" {
		t.Fatalf("saved=%s", savedVPN(t, c).VPN.Mode)
	}
	noRestart(t, c)
}

// Смена режима VPN не трогает общий sing-box канала и ЛВС (любой Apply ЛВС перезапускает канал).
func TestVPNCmdDoesNotApplyLAN(t *testing.T) {
	c, vsb := liveCore(t, map[string]any{"mode": "off"})
	lan := &fvSb{eff: api.Effective{LAN: true}}
	c.sb = lan
	c.tun.reconcile(context.Background(), "vpn-cmd")
	_ = vsb
	if lan.applied != 0 {
		t.Fatalf("vpn-cmd перезапустил sing-box канала/ЛВС: %d", lan.applied)
	}
	c.tun.reconcile(context.Background(), "net-changed") // контроль: другие причины ЛВС применяют (ЛВС в конфиге нет — снимается)
	if lan.applied == 0 {
		t.Fatalf("контроль: net-changed должен применять ЛВС")
	}
}

type lanPlat struct {
	fvPlat
	lan *bool
}

func (p *lanPlat) Interfaces() ([]api.Iface, error) {
	ifs, _ := p.fvPlat.Interfaces()
	if *p.lan {
		ifs = append(ifs, api.Iface{Name: singbox.AdapterName("testinst", "lan"), Up: true})
	}
	return ifs, nil
}

type lanSb struct {
	fvSb
	busy *bool // адаптер ещё держит прежнее ядро: открытие откатывается без TUN
	lan  *bool
}

func (s *lanSb) Apply(_ context.Context, e api.Effective) error {
	s.applied++
	if e.LAN && *s.busy {
		s.eff = api.Effective{}
		return nil // singbox сам откатился без TUN
	}
	s.eff = e
	*s.lan = e.LAN
	return nil
}

// Handover: адаптер ЛВС занят прежним ядром — чистка и одна повторная попытка поднимают TUN; ошибка не фатальна.
func TestLANRetriesOnceAfterBusyAdapter(t *testing.T) {
	busy, lan := true, false
	cleaned := 0
	sb := &lanSb{busy: &busy, lan: &lan}
	c := &core{log: &fake.Logger{}, plat: &lanPlat{lan: &lan}}
	g := &tunGuard{c: c, mode: "off", inst: "testinst", cleanFn: func(context.Context, []string) (cleanup.Report, error) {
		cleaned++
		busy = false // прежнее ядро вышло, адаптер освободился
		return cleanup.Report{}, nil
	}}
	c.tun = g
	if !g.applyLAN(context.Background(), sb, "start", true) {
		t.Fatalf("ЛВС не поднялась после повтора: state=%s why=%s", g.lanState, g.lanWhy)
	}
	if cleaned != 1 || sb.applied != 2 || g.lanOff {
		t.Fatalf("cleaned=%d applied=%d lanOff=%v", cleaned, sb.applied, g.lanOff)
	}
	// Если адаптер так и не освободился — одна попытка, дальше error (повтор по смене сети).
	busy, lan = true, false
	g.cleanFn = func(context.Context, []string) (cleanup.Report, error) { return cleanup.Report{}, errors.New("x") }
	sb.eff, sb.applied = api.Effective{}, 0
	if g.applyLAN(context.Background(), sb, "start", true) || sb.applied != 2 || !g.lanOff {
		t.Fatalf("applied=%d lanOff=%v", sb.applied, g.lanOff)
	}
}

// Handover: адаптер держит ещё ЖИВОЕ прежнее ядро — повтор подъёма по событию его выхода (фейковое событие), один раз.
func TestRetryOnPrevCoreExit(t *testing.T) {
	busy, lan := true, false
	sb := &lanSb{busy: &busy, lan: &lan}
	c := &core{log: &fake.Logger{}, plat: &lanPlat{lan: &lan}}
	prev := make(chan struct{})
	retried := make(chan struct{}, 4)
	g := &tunGuard{c: c, mode: "off", inst: "testinst", prevExit: prev,
		cleanFn:    func(context.Context, []string) (cleanup.Report, error) { return cleanup.Report{}, nil },
		onPrevExit: func(context.Context) { busy = false; retried <- struct{}{} }}
	c.tun = g
	if g.applyLAN(context.Background(), sb, "start", true) {
		t.Fatal("адаптер занят — ЛВС не должна подняться")
	}
	select {
	case <-retried:
		t.Fatal("повтор до выхода прежнего ядра")
	default:
	}
	close(prev) // событие: прежнее ядро вышло
	<-retried
	g.mu.Lock()
	ok := g.applyLAN(context.Background(), sb, "prev-exit", true)
	g.mu.Unlock()
	if !ok {
		t.Fatalf("после выхода прежнего ядра ЛВС должна подняться: %s", g.lanWhy)
	}
	g.lanOff = false
	busy = true
	g.applyLAN(context.Background(), sb, "start", true) // второй раз не взводится
	select {
	case <-retried:
		t.Fatal("повтор взведён второй раз")
	default:
	}
}

// Прежнее ядро не вышло — по дедлайну всё равно один повтор.
func TestRetryOnPrevCoreDeadline(t *testing.T) {
	busy, lan := true, false
	sb := &lanSb{busy: &busy, lan: &lan}
	c := &core{log: &fake.Logger{}, plat: &lanPlat{lan: &lan}}
	retried := make(chan struct{}, 1)
	g := &tunGuard{c: c, inst: "testinst", prevExit: make(chan struct{}), prevDeadline: 20 * time.Millisecond,
		cleanFn:    func(context.Context, []string) (cleanup.Report, error) { return cleanup.Report{}, nil },
		onPrevExit: func(context.Context) { retried <- struct{}{} }}
	c.tun = g
	g.applyLAN(context.Background(), sb, "start", true)
	<-retried
}
