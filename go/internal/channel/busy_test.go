package channel

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Ворота: одновременно не больше K, освободившийся слот отдаётся ожидающему по событию release.
func TestHSGateLimitsConcurrency(t *testing.T) {
	g := newHSGate(3)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rel, err := g.acquire(context.Background(), i)
			if err != nil {
				t.Error(err)
				return
			}
			time.Sleep(5 * time.Millisecond)
			rel()
		}(i)
	}
	wg.Wait()
	if g.maxSeen > 3 || g.begun != 12 {
		t.Fatalf("max=%d begun=%d", g.maxSeen, g.begun)
	}
	// отмена ожидающего не теряет слот
	g2 := newHSGate(1)
	rel, _ := g2.acquire(context.Background(), 0)
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { _, err := g2.acquire(ctx, 1); res <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-res; err == nil {
		t.Fatal("ждали отмену")
	}
	rel()
	if r2, err := g2.acquire(context.Background(), 2); err != nil {
		t.Fatal(err)
	} else {
		r2()
	}
}

// countListener — принимает TCP сразу; рукопожатие считается начатым, когда клиент прислал первый байт (баннер); молчит до закрытия.
func countListener(t *testing.T, cur, max *int32) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b := make([]byte, 1)
				if _, err := c.Read(b); err != nil {
					return
				}
				n := atomic.AddInt32(cur, 1)
				for {
					m := atomic.LoadInt32(max)
					if n <= m || atomic.CompareAndSwapInt32(max, m, n) {
						break
					}
				}
				defer atomic.AddInt32(cur, -1)
				_, _ = c.Read(b) // держим до обрыва клиентом
			}()
		}
	}()
	return l.Addr().String()
}

func TestRaceHandshakesNotMoreThanK(t *testing.T) {
	old := raceHandshakeCap
	raceHandshakeCap = 150 * time.Millisecond
	defer func() { raceHandshakeCap = old }()
	good := newSigner(t)
	var cur, max int32
	sb := &raceSB{paddr: map[string]string{}}
	for i := 0; i < 9; i++ {
		n := "p" + string(rune('a'+i))
		sb.paddr[n] = countListener(t, &cur, &max)
		sb.names = append(sb.names, n)
	}
	sb.paddr["ok"] = sshStub(t, good)
	sb.names = append(sb.names, "ok")
	c := newRaceChan(t, sb, good)
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil || win != "ok" {
		t.Fatalf("win=%s err=%v", win, err)
	}
	cl.Close()
	if m := atomic.LoadInt32(&max); m > int32(raceHandshakeK) || m == 0 {
		t.Fatalf("одновременных рукопожатий %d, лимит %d", m, raceHandshakeK)
	}
}

// eofListener — принимает TCP и сразу закрывает: рукопожатие обрывается EOF (как sshd при MaxStartups).
func eofListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return l.Addr().String()
}

func TestBusyVsDownClassification(t *testing.T) {
	good := newSigner(t)
	var be *serverBusyError
	// ≥2 пути дошли до SSH и все оборвались EOF — перегрузка
	sb := &raceSB{paddr: map[string]string{"a": eofListener(t), "b": eofListener(t), "c": eofListener(t), "dead": deadAddr(t)}}
	sb.names = []string{"a", "b", "c", "dead"}
	_, _, _, err := newRaceChan(t, sb, good).race(context.Background(), sb, sb.names)
	if !errors.As(err, &be) {
		t.Fatalf("ждали server-busy: %v", err)
	}
	// ни один не дошёл до SSH — сервер недоступен, не busy
	sb2 := &raceSB{paddr: map[string]string{"x": deadAddr(t), "y": deadAddr(t)}}
	sb2.names = []string{"x", "y"}
	_, _, _, err = newRaceChan(t, sb2, good).race(context.Background(), sb2, sb2.names)
	if err == nil || errors.As(err, &be) {
		t.Fatalf("ждали server-down, не busy: %v", err)
	}
	// дошёл один путь — мало для вывода о перегрузке
	sb3 := &raceSB{paddr: map[string]string{"a": eofListener(t), "dead": deadAddr(t)}}
	sb3.names = []string{"a", "dead"}
	_, _, _, err = newRaceChan(t, sb3, good).race(context.Background(), sb3, sb3.names)
	if err == nil || errors.As(err, &be) {
		t.Fatalf("один путь — не busy: %v", err)
	}
}

// Круг с busy: флаг, K=1, состояние down несёт Busy; успех снимает.
func TestBusyFlagLifecycle(t *testing.T) {
	good := newSigner(t)
	sb := &raceSB{paddr: map[string]string{"a": eofListener(t), "b": eofListener(t), "c": eofListener(t)}}
	sb.names = []string{"a", "b", "c"}
	c := newRaceChan(t, sb, good)
	if c.raceK() != raceHandshakeK {
		t.Fatal("K по умолчанию")
	}
	_, _, err := c.raceConnect(context.Background(), sb, sb.names, false, false, "")
	if err == nil || !c.isBusy() || c.raceK() != 1 {
		t.Fatalf("busy=%v K=%d err=%v", c.isBusy(), c.raceK(), err)
	}
	c.setEnd("down", "", "r", false, true)
	if st := c.State(); !st.Busy || !st.RoundEnd {
		t.Fatalf("состояние без Busy: %+v", st)
	}
}

// Замер идёт через ворота: не больше K рукопожатий одновременно, мс — от получения слота, без ожидания.
func TestMeasureThroughGate(t *testing.T) {
	old := raceHandshakeCap
	raceHandshakeCap = 150 * time.Millisecond
	defer func() { raceHandshakeCap = old }()
	good := newSigner(t)
	var cur, max int32
	sb := &raceSB{paddr: map[string]string{}}
	for i := 0; i < 8; i++ {
		n := "h" + string(rune('a'+i))
		sb.paddr[n] = countListener(t, &cur, &max)
		sb.names = append(sb.names, n)
	}
	sb.paddr["ok"] = sshStub(t, good)
	sb.names = append(sb.names, "ok") // ok — 9-й: ждёт слот за зависшими (≥150 мс)
	c := newRaceChan(t, sb, good)
	ms := c.measurePaths(sb.names)
	if m := atomic.LoadInt32(&max); m > int32(raceHandshakeK) || m == 0 {
		t.Fatalf("одновременных рукопожатий %d", m)
	}
	if v := ms["ok"]; v <= 0 || v >= 100 {
		t.Fatalf("мс включает ожидание слота: %d", v)
	}
}
