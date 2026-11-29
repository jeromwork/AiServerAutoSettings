package channel

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Отладочная имитация отказов (E6): путь или весь сервер «не отвечают» на стороне ПК, без правок сервера.
// Состояние только в памяти. Отказ идёт той же дорогой, что настоящий: ошибка рукопожатия → гонка, пометки путей, тревоги.

// FaultServer — цель «все пути канала».
const FaultServer = "server"

type faultState struct {
	mu     sync.Mutex
	on     map[string]bool
	server bool
	ev     chan struct{}
}

func (f *faultState) events() chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ev == nil {
		f.ev = make(chan struct{}, 1)
	}
	return f.ev
}

// SetFault включает/выключает имитацию отказа пути (или "server"). Включение рвёт живую сессию на этом пути.
func (c *chn) SetFault(target string, on bool) error {
	if target != FaultServer {
		ok := false
		for _, n := range c.sb.PathNames() {
			if n == target {
				ok = true
			}
		}
		if !ok {
			return fmt.Errorf("неизвестный путь %q (доступны: %s)", target, strings.Join(c.sb.PathNames(), ", "))
		}
	}
	ev := c.flt.events()
	c.flt.mu.Lock()
	if target == FaultServer {
		c.flt.server = on
	} else if on {
		if c.flt.on == nil {
			c.flt.on = map[string]bool{}
		}
		c.flt.on[target] = true
	} else {
		delete(c.flt.on, target)
	}
	c.flt.mu.Unlock()
	if on {
		select {
		case ev <- struct{}{}:
		default:
		}
	} else {
		c.Wake("fault-off") // отказ снят — ожидание после неудач прерывается событием
	}
	return nil
}

// FaultList — включённые цели (пути и, если включён, "server").
func (c *chn) FaultList() []string {
	c.flt.mu.Lock()
	defer c.flt.mu.Unlock()
	var out []string
	if c.flt.server {
		out = append(out, FaultServer)
	}
	for n := range c.flt.on {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (c *chn) faultBlocked(path string) bool {
	c.flt.mu.Lock()
	defer c.flt.mu.Unlock()
	return c.flt.server || c.flt.on[path]
}

// faultErr — ошибка рукопожатия пути с имитацией отказа (nil, если отказа нет).
func (c *chn) faultErr(path string) error {
	if c.faultBlocked(path) {
		return fmt.Errorf("fault-injected: путь %s", path)
	}
	return nil
}

// FaultBlocksAll — заблокирует ли включение target все пути (server, либо все имена путей окажутся в отказе).
func (c *chn) FaultBlocksAll(target string) bool {
	if target == FaultServer {
		return true
	}
	c.flt.mu.Lock()
	defer c.flt.mu.Unlock()
	if c.flt.server {
		return true
	}
	names := c.sb.PathNames()
	if len(names) == 0 {
		return false
	}
	for _, n := range names {
		if n != target && !c.flt.on[n] {
			return false
		}
	}
	return true
}
