package core

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/forward"
	"remoteagents/internal/platform"
	"remoteagents/internal/singbox"
)

const (
	netDebounce       = 700 * time.Millisecond
	netWatchMaxClosed = 5 // подряд закрытий WatchNet без единого события, после которых переоткрытие прекращается (error)
)

// resilientWatch — источник событий сети, переживающий закрытие канала WatchNet (ошибка netlink/сокета):
// логирует и сразу (без пауз) открывает заново; после переоткрытия шлёт событие, т.к. изменения за время
// простоя могли пропасть. Счётчик подряд закрытий без единого события сбрасывается на первом событии; при превышении
// maxClosed — error в журнал и выход (источник закрывается; смену сети дальше доставляют события канала/действия пользователя).
// Закрывается по ctx или по превышению лимита.
func resilientWatch(ctx context.Context, log api.Logger, open func(context.Context) <-chan struct{}, maxClosed int) <-chan struct{} {
	out := make(chan struct{}, 1)
	emit := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(out)
		closed := 0
		for first := true; ; first = false {
			wctx, cancel := context.WithCancel(ctx)
			in := open(wctx)
			if !first {
				emit()
			}
		loop:
			for {
				select {
				case <-ctx.Done():
					cancel()
					return
				case _, ok := <-in:
					if !ok {
						break loop
					}
					closed = 0
					emit()
				}
			}
			cancel()
			if ctx.Err() != nil {
				return
			}
			closed++
			if closed > maxClosed {
				log.Error("core: net-watch закрывается сразу после открытия, переоткрытие прекращено", "closed", closed-1)
				return
			}
			log.Warn("core: net-watch закрыт, переоткрываю", "closed", closed)
		}
	}()
	return out
}

// onForeign — появился/исчез чужой VPN: VPN-процесс перепривязывает default_interface (NetChanged), канал — underlay.
func (n *netReact) onForeign(ctx context.Context, underlay func()) {
	if n.sbReset != nil {
		n.sbReset(ctx)
	}
	if underlay != nil {
		underlay()
	}
}

// debounce сливает пачку событий (сеть при смене шлёт их десятки) в одно после тишины d. Таймер одноразовый, без опроса.
func debounce(ctx context.Context, in <-chan struct{}, d time.Duration) <-chan struct{} {
	out := make(chan struct{}, 1)
	go func() {
		defer close(out)
		var t *time.Timer
		var fire <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				if t != nil {
					t.Stop()
				}
				return
			case _, ok := <-in:
				if !ok {
					return
				}
				if t == nil {
					t = time.NewTimer(d) // timer-ok: B debounce после события смены сети
				} else {
					if !t.Stop() {
						select {
						case <-t.C:
						default:
						}
					}
					t.Reset(d)
				}
				fire = t.C
			case <-fire:
				fire = nil
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out
}

// netSignature — отпечаток физической сети: имя внешнего интерфейса и его адреса. Чужие TUN/Tailscale/Hyper-V
// (их маршруты и адреса меняются постоянно) в него не входят — на них канал не перестраивается.
func netSignature(ifs []api.Iface) string {
	name := platform.PickPhysical(ifs)
	if name == "" {
		return ""
	}
	var addrs []string
	for _, f := range ifs {
		if f.Name == name {
			addrs = append(addrs, f.Addrs...)
		}
	}
	sort.Strings(addrs)
	return name + "|" + strings.Join(addrs, ",")
}

// netReact — реакция на смену сети; зависимости вынесены для проверки.
type netReact struct {
	sig     func() string         // отпечаток физической сети
	sbReset func(context.Context) // sing-box: пересчитать интерфейс выхода / сбросить соединения
	chReset func()                // канал: оборвать попытку, круг путей с первого
	chUp    func() bool           // канал сейчас up
	log     api.Logger
	foreign func() string // чужой VPN (маршрут к 1.1.1.1); nil — не отслеживается
	last    string
	inited  bool
	lastFV  string
	fvInit  bool
}

// foreignChanged — имя чужого VPN изменилось с прошлого события (канал не трогаем).
func (n *netReact) foreignChanged() bool {
	if n.foreign == nil {
		return false
	}
	cur := n.foreign()
	changed := n.fvInit && cur != n.lastFV
	n.lastFV, n.fvInit = cur, true
	if changed {
		n.log.Info("foreign-vpn-changed", "foreign", cur)
	}
	return changed
}

// onChange вызывается после debounce. Перестраивает только при реальной смене физической сети.
func (n *netReact) onChange(ctx context.Context) bool {
	cur := n.sig()
	if cur == "" && n.last != "" {
		cur = n.last // физический не определился (появился/исчез наш TUN) — не смена сети для канала
	}
	changed := n.inited && cur != n.last
	n.last, n.inited = cur, true
	if !changed { // без реальной смены физической сети не реагируем (пустые события раз в минуту не пересобирают канал)
		return false
	}
	n.log.Info("net-changed", "physical", cur, "changed", changed)
	if n.sbReset != nil {
		n.sbReset(ctx)
	}
	if n.chReset != nil {
		n.chReset()
	}
	return true
}

func (c *core) watchNet(ctx context.Context) {
	n := &netReact{
		log: c.log,
		sig: func() string {
			ifs, err := c.plat.Interfaces()
			if err != nil {
				return ""
			}
			return netSignature(ifs)
		},
		sbReset: func(ctx context.Context) {
			c.retrySingbox(ctx)
			for _, box := range []api.Singbox{c.getVpnSb()} { // канальный sing-box не привязан к интерфейсу — не трогаем
				if sb, ok := box.(interface {
					NetChanged(context.Context) (bool, error)
				}); ok {
					if _, err := sb.NetChanged(ctx); err != nil {
						c.log.Warn("core: net-singbox", "err", err.Error())
					}
				}
			}
		},
		chReset: c.underlay,
		chUp: func() bool {
			if c.cfg != nil && !c.cfg.HasChannel() {
				return true // конфиг «только VPN»: канала нет, перестраиваем только при реальной смене сети
			}
			ch := c.getCh()
			return ch != nil && ch.State().State == "up"
		},
		foreign: c.plat.ForeignVPN,
	}
	n.last, n.inited = n.sig(), true
	n.lastFV, n.fvInit = n.foreign(), true
	for range debounce(ctx, resilientWatch(ctx, c.log, platform.WatchNet, netWatchMaxClosed), netDebounce) {
		go c.checkSysProxy(ctx, "net-changed") // macOS: прокси без своего события — по смене сети; на Windows дубль гасится сравнением
		rebuilt := n.onChange(ctx)
		c.retryUpdate()
		fc := n.foreignChanged()
		switch {
		case c.tun == nil:
		case rebuilt:
			if d := c.getDisk(); d != nil {
				d.NetChanged()
			}
			if fw, ok := c.getFw().(interface{ NetChanged() }); ok {
				fw.NetChanged()
			}
			c.tun.reconcile(ctx, "net-changed")
		case fc:
			n.onForeign(ctx, c.underlay)
			c.tun.reconcile(ctx, "foreign-changed")
		}
	}
}

// underlay — сеть под каналом изменилась (любая причина): channel.Underlay() (живую сессию не рвёт).
func (c *core) underlay() {
	if ch, ok := c.getCh().(interface{ Underlay() }); ok {
		ch.Underlay()
	}
}

// underlayOwn — сеть под каналом изменилась по нашему действию (остановка своего VPN): живую сессию проверяет канал,
// идущую попытку подключения не обрывает.
func (c *core) underlayOwn() {
	if ch, ok := c.getCh().(interface{ UnderlayOwn() }); ok {
		ch.UnderlayOwn()
		return
	}
	c.underlay()
}

// watchPower — события сна/пробуждения ОС → канал (Suspend/Resume). Без опроса; канал платформы закрыт — выходим.
func (c *core) watchPower(ctx context.Context) {
	for e := range platform.WatchPower(ctx) {
		ch := c.getCh()
		switch e {
		case platform.PowerSuspend:
			if p, ok := ch.(interface{ Suspend() }); ok {
				p.Suspend()
			}
		case platform.PowerResume:
			if p, ok := ch.(interface{ Resume() }); ok {
				p.Resume()
			}
			c.retryUpdate()
		}
	}
}

// watchLAN — события сети (без наших адаптеров) → через lanDebounce пересчитать, что в подсетях ЛВС наше, а что чужое.
func (c *core) watchLAN(ctx context.Context) {
	if c.cfg == nil || len(c.cfg.LAN) == 0 || c.tun == nil {
		return
	}
	w := &lanWatch{
		log:     c.log,
		compute: func() ([]netip.Prefix, []forward.Ceded) { return singbox.LANDecide(c.cfg, liveRoutes()) },
		apply:   func(ctx context.Context) { c.tun.reconcile(ctx, "lan-routes") },
	}
	c.lanFakeMu.Lock()
	c.lanCtx = ctx
	c.lanFakeMu.Unlock()
	c.lanProbe = &lanProber{cfg: func() *api.Config { return c.cfg }, log: c.log, probe: realLANProbe, notify: c.lanProbeChanged}
	w.onCeded = c.lanProbe.update
	w.run(ctx, debounce(ctx, resilientWatch(ctx, c.log, platform.WatchNet, netWatchMaxClosed), lanDebounce))
}
