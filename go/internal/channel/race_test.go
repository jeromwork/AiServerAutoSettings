package channel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

var realRaceVerify = raceVerify

// Остальные тесты гонки используют заглушку SSH без сессий: настоящая проверка включается в своих тестах.
func init() { raceVerify = func(context.Context, *ssh.Client) error { return nil } }

// sshExecStub — SSH-сервер, отвечающий на глобальные запросы (работающий путь); reject — только рукопожатие, на запросы молчит.
func sshExecStub(t *testing.T, hk ssh.Signer, reject bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(hk)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				if !reject {
					go ssh.DiscardRequests(reqs) // Go-сервер отвечает «нет» на неизвестный запрос — это и есть ответ
				}
				go func() {
					for nc := range chans {
						_ = nc.Reject(ssh.Prohibited, "test")
					}
				}()
				_ = conn.Wait()
			}()
		}
	}()
	return l.Addr().String()
}

// Рукопожатие прошло, а сервер не отвечает на запросы — путь не победитель; гонка продолжается и берёт рабочий.
func TestRaceHandshakeOKButSessionFailsIsNotWinner(t *testing.T) {
	raceVerify = realRaceVerify
	defer func(d time.Duration) { raceVerifyTimeout = d }(raceVerifyTimeout)
	raceVerifyTimeout = 300 * time.Millisecond
	defer func() { raceVerify = func(context.Context, *ssh.Client) error { return nil } }()
	good := newSigner(t)
	sb := &raceSB{paddr: map[string]string{"half": sshExecStub(t, good, true), "full": sshExecStub(t, good, false)}}
	sb.names = []string{"half", "full"}
	c := newRaceChan(t, sb, good)
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil || win != "full" {
		t.Fatalf("win=%s err=%v", win, err)
	}
	cl.Close()
	sb2 := &raceSB{paddr: map[string]string{"half": sshExecStub(t, good, true)}}
	sb2.names = []string{"half"}
	if _, _, w, err := newRaceChan(t, sb2, good).race(context.Background(), sb2, sb2.names); err == nil {
		t.Fatalf("путь без сессий выиграл: %s", w)
	}
}

// Первые кандидаты стартуют одновременно: зависшие не задерживают старт шестого при большом сдвиге.
func TestRaceFirstBatchStartsTogether(t *testing.T) {
	old := raceStagger
	raceStagger = 10 * time.Second
	oc := raceHandshakeCap
	raceHandshakeCap = 100 * time.Millisecond // зависшие рукопожатия освобождают слоты ворот по дедлайну
	defer func() { raceStagger, raceHandshakeCap = old, oc }()
	good := newSigner(t)
	sb := &raceSB{paddr: map[string]string{"ok": sshStub(t, good)}}
	for i := 0; i < 5; i++ {
		h, _ := hangListener(t)
		n := "h" + string(rune('a'+i))
		sb.paddr[n] = h
		sb.names = append(sb.names, n)
	}
	sb.names = append(sb.names, "ok")
	c := newRaceChan(t, sb, good)
	t0 := time.Now()
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil || win != "ok" || time.Since(t0) > 2*time.Second {
		t.Fatalf("win=%s err=%v el=%v", win, err, time.Since(t0))
	}
	cl.Close()
}

// Порядок конфига и relay (sparfum) не дают предпочтения: пути на равных, внутри группы — по замеру.
func TestRaceOrderRelayOnEqualTerms(t *testing.T) {
	names := []string{"vless-relay-sparfum", "hy2-sparfum", "hy2-x", "ws-a", "ssh-direct"}
	none := func(string) bool { return false }
	ms := map[string]int{"vless-relay-sparfum": 5, "hy2-sparfum": 9, "hy2-x": 80, "ws-a": 40}
	if got := raceOrder(names, ms, none, false, ""); got[0] != "vless-relay-sparfum" || got[1] != "hy2-sparfum" {
		t.Fatalf("relay с лучшим замером не первый: %v", got)
	}
}

// Первый батч гонки = K рукопожатий (шквала неаутентифицированных TCP нет).
func TestRaceBatchCoversAllPaths(t *testing.T) {
	if raceFirstBatch != raceHandshakeK || raceMaxInflight < raceFirstBatch {
		t.Fatalf("батч %d / inflight %d мал", raceFirstBatch, raceMaxInflight)
	}
}

// Победитель не names[0] (names[0] зависший) — не вызывает ни переключений, ни переподключений: сигналов kick/handover нет.
func TestRaceWinnerNotFirstNoReconnect(t *testing.T) {
	good := newSigner(t)
	h, _ := hangListener(t)
	sb := &raceSB{paddr: map[string]string{"sparfum": h, "ok": sshStub(t, good)}}
	sb.names = []string{"sparfum", "ok"}
	c := newRaceChan(t, sb, good)
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil || win != "ok" {
		t.Fatalf("win=%s err=%v", win, err)
	}
	cl.Close()
	select {
	case <-c.handover:
		t.Fatal("handover без события")
	case <-c.kick:
		t.Fatal("kick без события")
	case <-time.After(150 * time.Millisecond):
	}
}

// Ранг по реальной работе: рукопожатие + keepalive-ответ через путь; отказавший и зависший пути в замере отсутствуют.
func TestMeasurePathsBySSHKeepalive(t *testing.T) {
	good := newSigner(t)
	h, _ := hangListener(t)
	sb := &raceSB{paddr: map[string]string{"ok": sshStub(t, good), "dead": deadAddr(t), "hang": h}}
	sb.names = []string{"dead", "hang", "ok"}
	c := newRaceChan(t, sb, good)
	old := measureTimeout
	measureTimeout = time.Second
	defer func() { measureTimeout = old }()
	ms := c.measurePaths(sb.names)
	if ms["ok"] <= 0 || len(ms) != 1 {
		t.Fatalf("замер: %v", ms)
	}
}

// Метрика живой сессии: RTT keepalive обновляет замер текущего пути.
func TestLiveRTTUpdatesMetric(t *testing.T) {
	c := &chn{log: &fake.Logger{}}
	c.st = api.ChannelState{State: "up", Path: "p"}
	c.noteLiveRTT(42 * time.Millisecond)
	if c.msSnapshot()["p"] != 42 {
		t.Fatalf("%v", c.msSnapshot())
	}
}

type raceSB struct {
	selectorSB
	paddr map[string]string
	calls int32 // число обращений к PathAddr (попытки dial)
}

func (s *raceSB) PathAddr(n string) string {
	atomic.AddInt32(&s.calls, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paddr[n]
}

// hangListener принимает TCP и молчит (SSH-баннера нет); closed получает сигнал, когда клиент оборвал соединение.
func hangListener(t *testing.T) (addr string, closed chan struct{}) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	closed = make(chan struct{}, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				buf := make([]byte, 1)
				_, _ = c.Read(buf) // вернётся с ошибкой, когда клиент закроет
				c.Close()
				closed <- struct{}{}
			}()
		}
	}()
	return l.Addr().String(), closed
}

func deadAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

func newRaceChan(t *testing.T, sb *raceSB, hk ssh.Signer) *chn {
	t.Helper()
	_, cpriv, _ := ed25519.GenerateKey(rand.Reader)
	cfg := &api.Config{Servers: []api.Server{{Host: "203.0.113.1", Port: 22, User: "u", Key: marshalPEM(t, cpriv),
		HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hk.PublicKey())))}}}
	ch, err := New(cfg, sb, fake.NewAgentHost("tok"), &fake.Logger{}, fake.NewTraces("0123456789abcdef0123456789abcdef"), Options{PC: "pc-v3", DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return ch.(*chn)
}

func TestRaceOrder(t *testing.T) {
	names := []string{"hy2-x", "ws-clinic", "ssh-direct", "socks10808", "vless-direct", "tuic-x"}
	none := func(string) bool { return false }
	if got := raceOrder(names, nil, none, false, ""); !reflect.DeepEqual(got, names) {
		t.Fatalf("без чужого VPN и замера порядок по рангу: %v", got)
	}
	want := []string{"ws-clinic", "ssh-direct", "vless-direct", "hy2-x", "socks10808", "tuic-x"}
	if got := raceOrder(names, nil, none, true, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("чужой VPN: прямые первыми: %v", got)
	}
	ms := map[string]int{"tuic-x": 50, "hy2-x": 300}
	if got := raceOrder(names, ms, none, false, ""); got[0] != "tuic-x" || got[1] != "hy2-x" {
		t.Fatalf("замер: быстрый впереди: %v", got)
	}
	bad := func(n string) bool { return n == "hy2-x" }
	if got := raceOrder(names, nil, bad, false, ""); got[len(got)-1] != "hy2-x" {
		t.Fatalf("плохой последним: %v", got)
	}
	if got := raceOrder(names, nil, bad, true, "tuic-x"); got[0] != "tuic-x" {
		t.Fatalf("prefer первым: %v", got)
	}
}

// Зависший и отказавший пути не мешают: побеждает рабочий; зависший оборван (отмена), победа быстрее таймаута рукопожатия.
func TestRaceFirstSuccessWinsAndCancelsOthers(t *testing.T) {
	old := raceStagger
	raceStagger = 30 * time.Millisecond
	defer func() { raceStagger = old }()
	good := newSigner(t)
	hang, hangClosed := hangListener(t)
	sb := &raceSB{paddr: map[string]string{"hang": hang, "refused": deadAddr(t), "ok": sshStub(t, good)}}
	sb.names = []string{"hang", "refused", "ok"}
	c := newRaceChan(t, sb, good)
	t0 := time.Now()
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if win != "ok" {
		t.Fatalf("победитель %s", win)
	}
	if el := time.Since(t0); el > 2*time.Second {
		t.Fatalf("гонка ждала таймаут зависшего пути: %v", el)
	}
	select {
	case <-hangClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("зависший кандидат не отменён после победы")
	}
}

// Следующий кандидат стартует по сдвигу, не дожидаясь отказа зависшего: при сдвиге 40 мс победа на третьем месте — быстро.
func TestRaceStaggerStartsNextWithoutWaitingForHang(t *testing.T) {
	old := raceStagger
	raceStagger = 40 * time.Millisecond
	defer func() { raceStagger = old }()
	good := newSigner(t)
	h1, _ := hangListener(t)
	h2, _ := hangListener(t)
	sb := &raceSB{paddr: map[string]string{"h1": h1, "h2": h2, "ok": sshStub(t, good)}}
	sb.names = []string{"h1", "h2", "ok"}
	c := newRaceChan(t, sb, good)
	t0 := time.Now()
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil || win != "ok" {
		t.Fatalf("win=%s err=%v", win, err)
	}
	cl.Close()
	if el := time.Since(t0); el > time.Second {
		t.Fatalf("слишком долго: %v", el)
	}
}

// evSB — raceSB с управляемым Ready: событие (замена канала), а не время.
type evSB struct {
	*raceSB
	mu sync.Mutex
	rd chan struct{}
}

func (s *evSB) Ready() <-chan struct{} { s.mu.Lock(); defer s.mu.Unlock(); return s.rd }
func (s *evSB) newReady(closed bool) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rd = make(chan struct{})
	if closed {
		close(s.rd)
	}
	return s.rd
}

// Отказ TCP при перезапуске sing-box (Ready не готов) ждёт событие Ready и повторяется; при готовом Ready — отказ пути, без повтора.
func TestDialPathRefusedWaitsReadyEvent(t *testing.T) {
	good := newSigner(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	base := &raceSB{paddr: map[string]string{"p": addr}}
	base.names = []string{"p"}
	sb := &evSB{raceSB: base}
	sb.newReady(true)
	c := newRaceChan(t, base, good)
	c.sb = sb
	// Ready закрыт, порт закрыт — отказ настоящий, ответ сразу.
	t0 := time.Now()
	if _, _, err := c.dialPath(context.Background(), sb, "p"); err == nil || time.Since(t0) > 2*time.Second {
		t.Fatalf("ожидался немедленный отказ: %v", err)
	}
	// Перезапуск: Ready не закрыт; вход поднимается, затем событие Ready — повтор успешен.
	rd := sb.newReady(false)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(good)
	go func() {
		time.Sleep(50 * time.Millisecond)
		l4, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		t.Cleanup(func() { l4.Close() })
		go func() {
			for {
				cn, err := l4.Accept()
				if err != nil {
					return
				}
				go func() {
					conn, chans, reqs, err := ssh.NewServerConn(cn, cfg)
					if err != nil {
						return
					}
					go ssh.DiscardRequests(reqs)
					go func() {
						for nc := range chans {
							_ = nc.Reject(ssh.Prohibited, "t")
						}
					}()
					_ = conn.Wait()
				}()
			}
		}()
		close(rd) // событие Ready после подъёма входа
	}()
	cl, _, err := c.dialPath(context.Background(), sb, "p")
	if err != nil {
		t.Fatalf("после события Ready повтор не прошёл: %v", err)
	}
	cl.Close()
}

// Чужой отпечаток на всех путях — одна фатальная ошибка с «host key mismatch»; на одном — гонку выигрывает другой.
func TestRaceHostKeyMismatch(t *testing.T) {
	good, evil := newSigner(t), newSigner(t)
	sb := &raceSB{paddr: map[string]string{"a": sshStub(t, evil), "b": sshStub(t, evil)}}
	sb.names = []string{"a", "b"}
	c := newRaceChan(t, sb, good)
	_, _, _, err := c.race(context.Background(), sb, sb.names)
	if err == nil || !isHostKeyMismatch(err) {
		t.Fatalf("ожидался host key mismatch: %v", err)
	}
	sb.paddr["b"] = sshStub(t, good)
	cl, _, win, err := c.race(context.Background(), sb, sb.names)
	if err != nil || win != "b" {
		t.Fatalf("win=%s err=%v", win, err)
	}
	cl.Close()
}

// Отмена контекста (смена сети) обрывает гонку сразу, не по таймауту рукопожатия.
func TestRaceCancel(t *testing.T) {
	good := newSigner(t)
	h, _ := hangListener(t)
	sb := &raceSB{paddr: map[string]string{"h": h}}
	sb.names = []string{"h"}
	c := newRaceChan(t, sb, good)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	t0 := time.Now()
	_, _, _, err := c.race(ctx, sb, sb.names)
	if err == nil || time.Since(t0) > 2*time.Second {
		t.Fatalf("err=%v за %v", err, time.Since(t0))
	}
}

// Событие «спрос» при down: одна попытка на пачку запросов (debounce B), при up — игнор.
func TestDemandWhenDownSingleWake(t *testing.T) {
	good := newSigner(t)
	sb := &raceSB{paddr: map[string]string{}}
	c := newRaceChan(t, sb, good)
	c.mu.Lock()
	c.started = true
	c.st.State = "down"
	c.mu.Unlock()
	c.Demand()
	c.Demand()
	c.Demand()
	if len(c.demand) != 1 {
		t.Fatalf("ожидалась одна попытка, в очереди %d", len(c.demand))
	}
	<-c.demand
	c.mu.Lock()
	c.st.State = "up"
	c.demandAt = time.Time{}
	c.mu.Unlock()
	c.Demand()
	if len(c.demand) != 0 {
		t.Fatal("при up спрос игнорируется")
	}
}
