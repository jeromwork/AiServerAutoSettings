package forward

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

type upChannel struct{ fake.Channel }

func (upChannel) State() api.ChannelState { return api.ChannelState{State: "up"} }
func (upChannel) Subscribe() (<-chan api.ChannelState, func()) {
	ch := make(chan api.ChannelState)
	var once sync.Once
	return ch, func() { once.Do(func() { close(ch) }) }
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestBindAlertBusyThenFreed(t *testing.T) {
	busy, lanPort := freePort(t), freePort(t)
	foreign, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(busy))
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	cfg := &api.Config{Forwards: []api.ForwardCfg{{Listen: busy, ToHost: "127.0.0.1", ToPort: 1}}, LanProxy: &api.LanProxyCfg{Port: lanPort}}
	fw, err := New(cfg, &upChannel{}, api.NewPaths(t.TempDir()), &fake.Logger{}, fake.NewTraces("t-12345678"), api.Mode{})
	if err != nil {
		t.Fatal(err)
	}
	f := fw.(*Forwarder)
	got := make(chan string, 8)
	f.SetBindAlert(func(b string) { got <- b })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer f.Stop(context.Background())
	wait := func(want string) {
		t.Helper()
		select {
		case b := <-got:
			if b != want {
				t.Fatalf("занятые порты %q, ждали %q", b, want)
			}
		case <-time.After(5 * time.Second): // timer-ok: дедлайн теста
			t.Fatalf("нет сообщения %q", want)
		}
	}
	wait(strconv.Itoa(busy)) // порт проброса занят чужим процессом → сообщение, остальное работает
	foreign.Close()
	f.Rebind() // событие освобождения/Apply
	wait("")
}

// Порт освободился без каких-либо событий (сеть/канал) — привязка повторяется сама по дедлайну с растущей паузой, тревога снимается.
func TestBindAlertClearsByBackoffWithoutEvents(t *testing.T) {
	old := busyBackoff
	busyBackoff = []time.Duration{20 * time.Millisecond, 40 * time.Millisecond}
	defer func() { busyBackoff = old }()
	busy := freePort(t)
	foreign, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(busy))
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	cfg := &api.Config{Forwards: []api.ForwardCfg{{Listen: busy, ToHost: "127.0.0.1", ToPort: 1}}}
	fw, err := New(cfg, &upChannel{}, api.NewPaths(t.TempDir()), &fake.Logger{}, fake.NewTraces("t-12345678"), api.Mode{})
	if err != nil {
		t.Fatal(err)
	}
	f := fw.(*Forwarder)
	got := make(chan string, 8)
	f.SetBindAlert(func(b string) { got <- b })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer f.Stop(context.Background())
	select {
	case b := <-got:
		if b != strconv.Itoa(busy) {
			t.Fatalf("ждали занятый порт, получили %q", b)
		}
	case <-time.After(5 * time.Second): // timer-ok: дедлайн теста
		t.Fatal("нет сообщения о занятом порте")
	}
	foreign.Close() // без Rebind: только повтор по дедлайну
	select {
	case b := <-got:
		if b != "" {
			t.Fatalf("ждали снятие, получили %q", b)
		}
	case <-time.After(5 * time.Second): // timer-ok: дедлайн теста
		t.Fatal("тревога не снята повтором по дедлайну")
	}
	select {
	case b := <-got:
		t.Fatalf("дубль сообщения %q", b)
	case <-time.After(200 * time.Millisecond): // timer-ok: проверка отсутствия дублей
	}
}
