package core

import (
	"context"
	"testing"
)

func bannerKindOf(st map[string]any) string {
	b, _ := st["banner"].(map[string]any)
	k, _ := b["kind"].(string)
	return k
}

// Баннер в статусе: перекрытие (галочка) и fail-open (без галочки); при восстановлении исчезает.
func TestStatusBannerBlockedAndDirect(t *testing.T) {
	c, _ := newLockCore(true)
	g := c.tun
	if k := bannerKindOf(g.statusLocked()); k != "" {
		t.Fatalf("при работающем VPN баннера нет: %q", k)
	}
	g.mu.Lock()
	g.failLocked(context.Background(), "проверка туннеля не прошла")
	st := g.statusLocked()
	g.mu.Unlock()
	if bannerKindOf(st) != BannerBlocked {
		t.Fatalf("blocked: %v", st)
	}
	if txt := st["banner"].(map[string]any)["text"]; txt != VPNBannerText(BannerBlocked) {
		t.Fatalf("text: %v", txt)
	}
	g.mu.Lock()
	g.vpnState = "up"
	g.blocked.Store(false)
	st = g.statusLocked()
	g.mu.Unlock()
	if bannerKindOf(st) != "" {
		t.Fatalf("после восстановления баннер снят: %v", st)
	}

	c2, _ := newLockCore(false)
	g2 := c2.tun
	g2.mu.Lock()
	g2.failLocked(context.Background(), "x")
	g2.failLocked(context.Background(), "x")
	st = g2.statusLocked()
	g2.mu.Unlock()
	if bannerKindOf(st) != BannerDirect {
		t.Fatalf("failopen: %v", st)
	}
	if vpnBannerKind("off", "failopen", false) != "" {
		t.Fatal("в режиме off баннера нет")
	}
}

// Уведомление — один раз на переход, повторы молчат; после снятия новый сбой уведомляет снова.
func TestVPNNoticeOncePerTransition(t *testing.T) {
	var n VPNNotice
	if _, f := n.Update(""); f {
		t.Fatal("пусто — тишина")
	}
	if txt, f := n.Update(BannerBlocked); !f || txt != VPNBannerText(BannerBlocked) {
		t.Fatalf("первый переход: %q %v", txt, f)
	}
	if _, f := n.Update(BannerBlocked); f {
		t.Fatal("повтор не уведомляет")
	}
	if _, f := n.Update(""); f {
		t.Fatal("восстановление без всплывающего сообщения")
	}
	if _, f := n.Update(BannerDirect); !f {
		t.Fatal("новый сбой уведомляет")
	}
	if _, f := n.Update(BannerBlocked); !f {
		t.Fatal("смена вида уведомляет")
	}
}
