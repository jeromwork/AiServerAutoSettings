package core

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

type faultCh struct {
	api.Channel
	on  map[string]bool
	all bool
}

func (f *faultCh) FaultBlocksAll(t string) bool { return f.all || t == "server" }

func (f *faultCh) SetFault(t string, on bool) error { f.on[t] = on; return nil }
func (f *faultCh) FaultList() []string              { return nil }

func faultAlertText(c *core) string {
	for _, a := range c.alerts.List() {
		if a.ID == AlertFault {
			return a.Text
		}
	}
	return ""
}

func TestFaultExit104AndAlert(t *testing.T) {
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}}
	defer faultExit104.Store(false)
	if _, err := c.Fault(context.Background(), "exit104", "on"); err != nil {
		t.Fatal(err)
	}
	if !faultExit104.Load() {
		t.Fatal("exit104 не включён")
	}
	if _, _, err := fetchExitFault(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "fault-injected") {
		t.Fatalf("ожидался fault-injected: %v", err)
	}
	if txt := faultAlertText(c); !strings.Contains(txt, "Включена имитация отказа") || !strings.Contains(txt, "exit104") {
		t.Fatalf("тревога: %q", txt)
	}
	if _, err := c.Fault(context.Background(), "exit104", "off"); err != nil {
		t.Fatal(err)
	}
	if faultExit104.Load() || faultAlertText(c) != "" {
		t.Fatal("off не снял отказ и тревогу")
	}
}

func TestFaultPortHeldWhileOn(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}}
	tg := "port:" + strconv.Itoa(port)
	if _, err := c.Fault(context.Background(), tg, "on"); err != nil {
		t.Fatal(err)
	}
	if l2, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
		l2.Close()
		t.Fatal("порт не занят")
	}
	if _, err := c.Fault(context.Background(), tg, "off"); err != nil {
		t.Fatal(err)
	}
	l3, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("порт не освобождён: %v", err)
	}
	l3.Close()
}

func TestFaultPathGoesToChannel(t *testing.T) {
	fc := &faultCh{on: map[string]bool{}}
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}, ch: fc}
	if list, err := c.Fault(context.Background(), "ws-sslip", "on"); err != nil || len(list) != 1 || !fc.on["ws-sslip"] {
		t.Fatalf("list=%v err=%v on=%v", list, err, fc.on)
	}
	if _, err := c.Fault(context.Background(), "ws-sslip", "off"); err != nil || fc.on["ws-sslip"] {
		t.Fatalf("off: %v", err)
	}
}

func TestFaultForDeadlineAutoOff(t *testing.T) {
	fc := &faultCh{on: map[string]bool{}}
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}, ch: fc}
	if _, err := c.FaultFor(context.Background(), "ws-sslip", "on", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if !fc.on["ws-sslip"] {
		t.Fatal("не включён")
	}
	deadline := time.Now().Add(3 * time.Second)
	for faultAlertText(c) != "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if fc.on["ws-sslip"] || faultAlertText(c) != "" {
		t.Fatal("дедлайн не снял отказ")
	}
}

func TestFaultServerRequiresFor(t *testing.T) {
	fc := &faultCh{on: map[string]bool{}}
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}, ch: fc}
	if _, err := c.Fault(context.Background(), "server", "on"); err == nil || !strings.Contains(err.Error(), "--for") {
		t.Fatalf("server без --for должен отвергаться: %v", err)
	}
	if fc.on["server"] {
		t.Fatal("отказ включён вопреки ошибке")
	}
	if _, err := c.FaultFor(context.Background(), "server", "on", 5*time.Minute+time.Second); err == nil {
		t.Fatal(">5 мин должно отвергаться")
	}
	if fc.on["server"] {
		t.Fatal("отказ включён вопреки ошибке")
	}
	if _, err := c.FaultFor(context.Background(), "server", "on", 5*time.Minute); err != nil {
		t.Fatalf("ровно 5 мин допустимо: %v", err)
	}
	_, _ = c.Fault(context.Background(), "server", "off")
	fc.all = true // последний из путей: набор блокирует всё
	if _, err := c.Fault(context.Background(), "ws-sslip", "on"); err == nil {
		t.Fatal("набор, блокирующий все пути, без --for должен отвергаться")
	}
}

// staleSb — подставной VPN: Ready() с третьего вызова отдаёт другой канал (процесс VPN перезапущен за время проверки).
type staleSb struct {
	api.Singbox
	n    atomic.Int32
	a, b chan struct{}
}

func (s *staleSb) Effective() api.Effective { return api.Effective{VPN: true} }
func (s *staleSb) ChanAddr() string         { return "127.0.0.1:56365" }
func (s *staleSb) Ready() <-chan struct{} {
	if s.n.Add(1) >= 3 {
		return s.b
	}
	return s.a
}

// Ошибка проверки выхода при смене поколения VPN — результат устарел: не пишется ни exit, ни отказ «выход мёртв».
func TestCheckExitStaleGenNotDead(t *testing.T) {
	faultExit104.Store(true)
	defer faultExit104.Store(false)
	sb := &staleSb{a: make(chan struct{}), b: make(chan struct{})}
	c := &core{log: &fake.Logger{}, vsb: sb}
	g := &tunGuard{c: c}
	g.checkExit(context.Background(), "up")
	if g.exitDead.Load() || g.exit.Load() != nil {
		t.Fatalf("устаревший результат записан: dead=%v exit=%v", g.exitDead.Load(), g.exit.Load())
	}
}
