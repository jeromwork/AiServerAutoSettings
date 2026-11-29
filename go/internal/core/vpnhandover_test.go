package core

import (
	"context"
	"testing"

	"remoteagents/internal/api"
)

type hoChan struct {
	ulChan
	vsb       *fvSbRef
	vpnAtCall []bool
}

type fvSbRef = fvSb

func (c *hoChan) HandoverDirect(context.Context) api.HandoverResult {
	c.vpnAtCall = append(c.vpnAtCall, c.vsb.eff.VPN)
	return api.HandoverResult{Need: true, From: "ws-sslip", To: "ssh-direct", OK: true}
}

// Переход сессии выполняется до применения VPN: при включении и при выключении.
func TestVPNHandoverBeforeApply(t *testing.T) {
	c, vsb := liveCore(t, map[string]any{"mode": "auto"})
	ch := &hoChan{vsb: vsb}
	c.ch = ch
	ctx := context.Background()
	c.tun.reconcile(ctx, "vpn-cmd")
	c.tun.setMode(ctx, "off")
	if len(ch.vpnAtCall) != 2 || ch.vpnAtCall[0] || !ch.vpnAtCall[1] {
		t.Fatalf("vpn на момент перехода: %v (ожидалось [false true])", ch.vpnAtCall)
	}
}
