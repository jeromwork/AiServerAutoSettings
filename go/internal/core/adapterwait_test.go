package core

import (
	"context"
	"remoteagents/internal/singbox"
	"sync/atomic"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
	"remoteagents/internal/cleanup"
)

func adapterGuard(lan *bool) (*tunGuard, *fvSb) {
	sb := &fvSb{}
	c := &core{log: &fake.Logger{}, plat: &lanPlat{lan: lan}, sb: sb}
	g := &tunGuard{c: c, inst: "testinst"}
	c.tun = g
	return g, sb
}

// Адаптер убитого процесса ещё есть: повтор — по событию его исчезновения (не по таймеру), один раз; удаление не нужно.
func TestAdapterRetryOnDisappearEvent(t *testing.T) {
	lan := true
	g, _ := adapterGuard(&lan)
	ev := make(chan struct{}, 1)
	retried := make(chan struct{}, 4)
	var removed atomic.Int32
	g.watchFn = func(context.Context) <-chan struct{} { return ev }
	g.removeFn = func(context.Context, string) error { removed.Add(1); return nil }
	g.onAdapterFree = func(context.Context) { retried <- struct{}{} }
	g.armAdapterRetry(context.Background(), "lan")
	g.armAdapterRetry(context.Background(), "lan") // второй раз не взводится
	ev <- struct{}{}                               // событие, но адаптер ещё стоит — ждём дальше
	select {
	case <-retried:
		t.Fatal("повтор при живом адаптере")
	case <-time.After(50 * time.Millisecond): // timer-ok: тест отрицательного результата
	}
	lan = false // адаптер исчез
	ev <- struct{}{}
	<-retried
	select {
	case <-retried:
		t.Fatal("повтор взведён дважды")
	case <-time.After(30 * time.Millisecond): // timer-ok: тест отрицательного результата
	}
	if removed.Load() != 0 {
		t.Fatal("исчезнувший адаптер удалён принудительно")
	}
}

// Адаптер так и висит: по дедлайну удаляется свой адаптер по имени и делается повтор; пока наш sing-box держит TUN — не удаляется.
func TestAdapterRemovedByNameOnDeadline(t *testing.T) {
	lan := true
	g, sb := adapterGuard(&lan)
	g.adDeadline = 20 * time.Millisecond
	g.watchFn = func(context.Context) <-chan struct{} { return make(chan struct{}) }
	got := make(chan string, 2)
	g.removeFn = func(_ context.Context, n string) error { got <- n; return nil }
	retried := make(chan struct{}, 2)
	g.onAdapterFree = func(context.Context) { retried <- struct{}{} }
	g.armAdapterRetry(context.Background(), "lan")
	<-retried
	select {
	case n := <-got:
		if n != singbox.AdapterName("testinst", "lan") {
			t.Fatalf("удалён не тот адаптер: %s", n)
		}
	default:
		t.Fatal("висящий свой адаптер не удалён")
	}
	// TUN держит наш sing-box — адаптер живой, не удаляем
	g.adRetried = nil
	sb.eff = api.Effective{LAN: true}
	g.armAdapterRetry(context.Background(), "lan")
	<-retried
	select {
	case n := <-got:
		t.Fatalf("удалён адаптер, который держит наш sing-box: %s", n)
	default:
	}
	// подъём TUN сбрасывает «один раз»
	g.finish(api.Effective{LAN: true})
	if g.adRetried["lan"] {
		t.Fatal("после подъёма повтор не сброшен")
	}
}

// Адаптера нет — ждать нечего: ни ожидания, ни удаления.
func TestAdapterRetryNotArmedWithoutAdapter(t *testing.T) {
	lan := false
	g, _ := adapterGuard(&lan)
	g.watchFn = func(context.Context) <-chan struct{} { t.Fatal("ожидание без адаптера"); return nil }
	g.armAdapterRetry(context.Background(), "lan")
	if g.adRetried["lan"] {
		t.Fatal("взведено без адаптера")
	}
}

// Чистка мёртвых адаптеров и открытие TUN не идут одновременно.
func TestCleanAndTunOpenSerialized(t *testing.T) {
	lan := false
	g, sb := adapterGuard(&lan)
	release := make(chan struct{})
	started := make(chan struct{})
	g.cleanFn = func(context.Context, []string) (cleanup.Report, error) {
		close(started)
		<-release
		return cleanup.Report{}, nil
	}
	go g.cleanDeadTun(context.Background(), "t")
	<-started
	done := make(chan struct{})
	go func() { _ = g.applyTun(context.Background(), sb, api.Effective{LAN: true}); close(done) }()
	select {
	case <-done:
		t.Fatal("открытие TUN прошло во время чистки")
	case <-time.After(50 * time.Millisecond): // timer-ok: тест отрицательного результата
	}
	close(release)
	<-done
	if sb.applied != 1 {
		t.Fatalf("applied=%d", sb.applied)
	}
}

// Падение sing-box с TUN при ещё стоящем адаптере убитого процесса взводит повтор по его исчезновению (а не ждёт случайной «смены сети»).
func TestTunCrashArmsAdapterRetry(t *testing.T) {
	lan := true
	g, _ := adapterGuard(&lan)
	ev := make(chan struct{}, 1)
	retried := make(chan struct{}, 2)
	g.watchFn = func(context.Context) <-chan struct{} { return ev }
	g.onAdapterFree = func(context.Context) { retried <- struct{}{} }
	g.onTunCrash(context.Background(), api.Effective{LAN: true})
	lan = false
	ev <- struct{}{}
	<-retried
}
