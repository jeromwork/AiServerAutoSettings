package channel

import (
	"context"
	"net"
	"strconv"
	"time"

	"remoteagents/internal/api"
)

// handoverLimit — предел ожидания подтверждения новой сессии (тесты подменяют).
var handoverLimit = 5 * time.Second

// handoverReq — запрос сессии: поднять соединение прямым дозвоном ядра и подтвердить результат.
type handoverReq struct {
	ctx  context.Context
	done chan bool // буфер 1: сессия отвечает один раз
}

func (c *chn) setDirect(b bool) {
	c.mu.Lock()
	c.directSess = b
	c.mu.Unlock()
}

func (c *chn) takeHandoverReq() *handoverReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	rq := c.hreq
	c.hreq = nil
	if rq != nil && rq.ctx.Err() != nil {
		return nil
	}
	return rq
}

// connectDirect — прямой дозвон ядра до сервера (мимо sing-box), как ssh-direct в channel.dialG.
func (c *chn) connectDirect(ctx context.Context) (*conn, error) {
	if c.directFn != nil {
		return c.directFn(ctx)
	}
	return c.connect(ctx, "ssh-direct", net.JoinHostPort(c.sv.Host, strconv.Itoa(c.sv.Port)))
}

// HandoverDirect — перед сменой режима нашего VPN: если живая сессия идёт через локальный sing-box (ws-sslip и т. п.),
// переводит её на путь, который ядро дозванивает само (ssh-direct), существующим механизмом handover (новая сессия, потом закрытие старой).
// Ждёт событие подтверждения не дольше handoverLimit. Need=false — переводить нечего (сессия не up или уже прямая).
func (c *chn) HandoverDirect(ctx context.Context) api.HandoverResult {
	c.mu.Lock()
	st, direct := c.st, c.directSess
	started := c.started && c.cancel != nil
	c.mu.Unlock()
	if c.sb == nil || c.o.Mode.NoSingbox || !started || st.State != "up" || direct {
		return api.HandoverResult{}
	}
	res := api.HandoverResult{Need: true, From: st.Path, To: "ssh-direct"}
	if !c.directWorks() {
		res.Skip, res.Why = true, "нет работающего пути, который ядро дозванивает само"
		return res
	}
	rctx, cancel := context.WithTimeout(ctx, handoverLimit)
	defer cancel()
	rq := &handoverReq{ctx: rctx, done: make(chan bool, 1)}
	c.mu.Lock()
	c.hreq = rq
	c.mu.Unlock()
	select {
	case c.handover <- struct{}{}:
	default:
	}
	select {
	case res.OK = <-rq.done:
		if !res.OK {
			res.Why = "новая сессия не поднялась"
		}
	case <-rctx.Done(): // timer-ok: предел ожидания подтверждения
		res.Why = "новая сессия не подтвердилась вовремя"
		c.mu.Lock()
		if c.hreq == rq {
			c.hreq = nil
		}
		c.mu.Unlock()
		select { // снять неиспользованный запрос, чтобы он не вызвал обычный handover
		case <-c.handover:
		default:
		}
	}
	return res
}

// directWorks — ssh-direct есть среди путей, не помечен плохим и в последней гонке/замере отвечал.
func (c *chn) directWorks() bool {
	if c.isBad("ssh-direct") || c.msSnapshot()["ssh-direct"] <= 0 {
		return false
	}
	for _, n := range c.sb.PathNames() {
		if n == "ssh-direct" {
			return true
		}
	}
	return false
}
