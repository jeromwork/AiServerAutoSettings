package core

import (
	"context"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

// Без прав TUN не стартует: sing-box не трогаем, режим и счётчик неудач не меняются, причина — «нужны права администратора (root)».
func TestVPNRefusedWithoutAdmin(t *testing.T) {
	sb := &fvSb{}
	c := &core{log: &fake.Logger{}, plat: &fvPlat{}, vsb: sb, sb: &fvSb{}, cfg: &api.Config{}}
	admin := false
	c.tun = &tunGuard{c: c, mode: "auto", vpnState: "off", lanState: "off", inst: "testinst", isAdmin: func() bool { return admin }}
	got, why := c.tun.applyVPN(context.Background(), sb, "test", true)
	if got || why != NeedAdminWhy || sb.applied != 0 {
		t.Fatalf("got=%v why=%q applied=%d", got, why, sb.applied)
	}
	lsb := &fvSb{}
	if c.tun.applyLAN(context.Background(), lsb, "test", true) || lsb.applied != 0 || c.tun.lanState != "error" || c.tun.lanWhy != NeedAdminWhy {
		t.Fatalf("lan: state=%s why=%q applied=%d", c.tun.lanState, c.tun.lanWhy, lsb.applied)
	}
	admin = true
	if _, why := c.tun.applyVPN(context.Background(), sb, "test", true); why == NeedAdminWhy || sb.applied != 1 {
		t.Fatalf("с правами должен запускаться: why=%q applied=%d", why, sb.applied)
	}
}
