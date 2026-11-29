package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"remoteagents/internal/api"
)

// Отладочная имитация отказов на стороне ПК (E6). Состояние только в памяти: перезапуск ядра сбрасывает всё.
// Цели: имя пути канала, "server" (все пути), "exit104" (проверка выхода видит «104 мёртв»), "port:<N>" (порт занят «чужим» процессом).

// AlertFault — предупреждение «включена имитация отказа» (чтобы не забыть).
const AlertFault = "fault-injection"

var faultExit104 atomic.Bool // проверка выхода VPN получает отказ вместо адреса

// faultable — канал с поддержкой имитации (internal/channel).
type faultable interface {
	SetFault(target string, on bool) error
	FaultList() []string
}

type faultCore struct {
	mu    sync.Mutex
	chOn  map[string]bool // цели канала (для повторного применения к новому каналу)
	ports map[int]net.Listener
}

// Fault — `debug fault <target> on|off|list`: возвращает список включённых целей.
func (c *core) Fault(ctx context.Context, target, op string) ([]string, error) {
	switch op {
	case "list":
		return c.faultList(), nil
	case "on", "off":
	default:
		return nil, fmt.Errorf("операция %q: ожидалось on|off|list", op)
	}
	on := op == "on"
	f := &c.flt
	switch {
	case target == "exit104":
		faultExit104.Store(on)
		if on && c.tun != nil {
			go c.tun.checkExit(context.WithoutCancel(ctx), "button") // событие: сразу показать, как программа видит «104 мёртв»
		}
	case strings.HasPrefix(target, "port:"):
		n, err := strconv.Atoi(strings.TrimPrefix(target, "port:"))
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("port:<1..65535>")
		}
		if err := f.setPort(n, on); err != nil {
			return nil, err
		}
	default:
		ch, _ := c.getCh().(faultable)
		if ch == nil {
			return nil, errors.New("канала нет (режим без канала): имитировать отказ пути нечему")
		}
		if err := ch.SetFault(target, on); err != nil {
			return nil, err
		}
		f.mu.Lock()
		if f.chOn == nil {
			f.chOn = map[string]bool{}
		}
		if on {
			f.chOn[target] = true
		} else {
			delete(f.chOn, target)
		}
		f.mu.Unlock()
	}
	ev := "fault-off"
	if on {
		ev = "fault-on"
	}
	c.log.Warn(ev, "target", target)
	c.faultAlert()
	return c.faultList(), nil
}

func (f *faultCore) setPort(n int, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !on {
		if l := f.ports[n]; l != nil {
			_ = l.Close()
			delete(f.ports, n)
		}
		return nil
	}
	if f.ports[n] != nil {
		return nil
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(n)))
	if err != nil {
		return fmt.Errorf("порт %d уже занят: %w", n, err)
	}
	if f.ports == nil {
		f.ports = map[int]net.Listener{}
	}
	f.ports[n] = l
	go func() {
		for {
			cn, err := l.Accept()
			if err != nil {
				return
			}
			_ = cn.Close()
		}
	}()
	return nil
}

func (c *core) faultList() []string {
	var out []string
	f := &c.flt
	f.mu.Lock()
	for t := range f.chOn {
		out = append(out, t)
	}
	for n := range f.ports {
		out = append(out, "port:"+strconv.Itoa(n))
	}
	f.mu.Unlock()
	if faultExit104.Load() {
		out = append(out, "exit104")
	}
	sort.Strings(out)
	return out
}

// faultAlert — тревога warn со списком включённых отказов; снимается, когда список пуст.
func (c *core) faultAlert() {
	if l := c.faultList(); len(l) > 0 {
		c.alertSet(AlertFault, AlertWarn, "Включена имитация отказа: "+strings.Join(l, ", "))
	} else {
		c.alertClear(AlertFault)
	}
}

// faultReapply — новый канал (перезапуск компонентов) получает прежние цели.
func (c *core) faultReapply(ch api.Channel) {
	fc, _ := ch.(faultable)
	if fc == nil {
		return
	}
	c.flt.mu.Lock()
	var ts []string
	for t := range c.flt.chOn {
		ts = append(ts, t)
	}
	c.flt.mu.Unlock()
	for _, t := range ts {
		if fc.SetFault(t, true) != nil {
			c.flt.mu.Lock()
			delete(c.flt.chOn, t)
			c.flt.mu.Unlock()
		}
	}
}
