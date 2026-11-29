package core

import (
	"context"
	"sync/atomic"
	"testing"

	"remoteagents/internal/api"
)

type ulChan struct {
	api.Channel
	full, own atomic.Int32
}

func (c *ulChan) State() api.ChannelState { return api.ChannelState{State: "up"} }
func (c *ulChan) Underlay()               { c.full.Add(1) }
func (c *ulChan) UnderlayOwn()            { c.own.Add(1) }

// /vpn off: останавливается только процесс VPN; канальный sing-box и ЛВС не применяются, а канал получает мягкую проверку
// (UnderlayOwn), а не полный Underlay, который обрывает идущую попытку подключения. Старт VPN — полный Underlay (как раньше).
func TestVPNOffTouchesOnlyVPNProcess(t *testing.T) {
	c, vsb := liveCore(t, map[string]any{"mode": "auto"})
	ch := &ulChan{}
	c.ch = ch
	lan := &fvSb{eff: api.Effective{LAN: true}}
	c.sb = lan
	ctx := context.Background()
	c.tun.reconcile(ctx, "vpn-cmd") // auto: VPN поднимается
	if !vsb.eff.VPN || ch.full.Load() != 1 || ch.own.Load() != 0 {
		t.Fatalf("старт: vpn=%v full=%d own=%d", vsb.eff.VPN, ch.full.Load(), ch.own.Load())
	}
	c.tun.setMode(ctx, "off")
	if vsb.eff.VPN {
		t.Fatal("off: процесс VPN не остановлен")
	}
	if ch.full.Load() != 1 || ch.own.Load() != 1 {
		t.Fatalf("off: full=%d own=%d (нужен один мягкий и ни одного нового полного)", ch.full.Load(), ch.own.Load())
	}
	if lan.applied != 0 || !lan.eff.LAN {
		t.Fatalf("off тронул sing-box канала/ЛВС: applied=%d lan=%v", lan.applied, lan.eff.LAN)
	}
	c.tun.setMode(ctx, "only") // режимы only/auto: тот же запрет на канальный sing-box
	c.tun.setMode(ctx, "auto")
	if lan.applied != 0 {
		t.Fatalf("only/auto тронули sing-box канала/ЛВС: %d", lan.applied)
	}
}
