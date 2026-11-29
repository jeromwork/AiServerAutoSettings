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
	"time"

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
	// FaultBlocksAll — заблокирует ли включение target ВСЕ пути канала (с учётом уже включённых).
	FaultBlocksAll(target string) bool
}

// FaultMaxFor — предел --for для целей, блокирующих все пути (иначе ПК теряет управление до перезапуска).
const FaultMaxFor = 5 * time.Minute

type faultCore struct {
	mu     sync.Mutex
	chOn   map[string]bool // цели канала (для повторного применения к новому каналу)
	ports  map[int]net.Listener
	timers map[string]*time.Timer // дедлайны автоснятия по цели
}

// Fault — `debug fault <target> on|off|list`: возвращает список включённых целей.
func (c *core) Fault(ctx context.Context, target, op string) ([]string, error) {
	return c.FaultFor(ctx, target, op, 0)
}

// FaultFor — как Fault, но с автоснятием через dur (0 — без дедлайна). Для server и наборов, блокирующих все пути, dur обязателен и ≤ FaultMaxFor.
func (c *core) FaultFor(ctx context.Context, target, op string, dur time.Duration) ([]string, error) {
	return c.fault(ctx, target, op, dur, "")
}

func (c *core) fault(ctx context.Context, target, op string, dur time.Duration, reason string) ([]string, error) {
	switch op {
	case "list":
		return c.faultList(), nil
	case "on", "off":
	default:
		return nil, fmt.Errorf("операция %q: ожидалось on|off|list", op)
	}
	on := op == "on"
	f := &c.flt
	if dur < 0 {
		return nil, errors.New("--for: длительность должна быть положительной")
	}
	if on {
		if err := c.faultCheckFor(target, dur); err != nil {
			return nil, err
		}
	}
	switch {
	case target == "exit104":
		faultExit104.Store(on)
		if on && c.tun != nil {
			go c.tun.checkExit(context.WithoutCancel(ctx), "button") // событие: сразу показать, как программа видит «104 мёртв»
		}
		if !on && c.tun != nil {
			c.tun.recheckExitDead(context.WithoutCancel(ctx), "fault-off") // отказ снят (в т.ч. дедлайном): тревога exit104-dead снимается перепроверкой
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
	f.setTimer(target, nil)
	if on && dur > 0 {
		t := time.AfterFunc(dur, func() { // timer-ok: A одноразовый дедлайн автоснятия имитации отказа
			if _, err := c.fault(context.Background(), target, "off", 0, "deadline"); err != nil {
				c.log.Warn("fault-off-failed", "target", target, "err", err.Error())
			}
		})
		f.setTimer(target, t)
	}
	if reason != "" {
		c.log.Warn(ev, "target", target, "reason", reason)
	} else if on && dur > 0 {
		c.log.Warn(ev, "target", target, "for", dur.String())
	} else {
		c.log.Warn(ev, "target", target)
	}
	c.faultAlert()
	return c.faultList(), nil
}

func (f *faultCore) setTimer(target string, t *time.Timer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if old := f.timers[target]; old != nil {
		old.Stop()
		delete(f.timers, target)
	}
	if t != nil {
		if f.timers == nil {
			f.timers = map[string]*time.Timer{}
		}
		f.timers[target] = t
	}
}

// faultCheckFor — правило дедлайна: цели, блокирующие все пути канала, только с --for ≤ 5 мин.
func (c *core) faultCheckFor(target string, dur time.Duration) error {
	if target == "exit104" || strings.HasPrefix(target, "port:") {
		return nil
	}
	ch, _ := c.getCh().(faultable)
	if ch == nil || !ch.FaultBlocksAll(target) {
		return nil
	}
	if dur == 0 {
		return fmt.Errorf("цель %q блокирует все пути канала: нужен --for <длительность> (до %s), иначе ПК потеряет управление до перезапуска", target, FaultMaxFor)
	}
	if dur > FaultMaxFor {
		return fmt.Errorf("--for %s больше предела %s для цели, блокирующей все пути канала", dur, FaultMaxFor)
	}
	return nil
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
