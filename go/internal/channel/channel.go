// Package channel keeps the ssh session to the server alive (plan 5.1): reverse
// port to the local agent, probe/claim protocol of "ra-lab session", reconnect on drop.
package channel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"remoteagents/internal/api"
)

const (
	rportFirst = 13000
	rportCount = 7000
	probeSize  = 65536
	sbWait     = 15 * time.Second // wait for sing-box before ssh-direct
	upTimeout  = 40 * time.Second // from ssh up to RALAB-CHANNEL-UP
)

const reasonNetChanged = "сеть сменилась, перестраиваю"

// maxFailRounds — сколько кругов неудач подряд повторяем сразу (без пауз); дальше — ошибка и ожидание события.
const maxFailRounds = 3

var pcName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type Options struct {
	PC, Version, Rollback  string
	Mode                   api.Mode
	DialTimeout, Keepalive time.Duration
	ForeignVPN             func() string // имя чужого VPN-интерфейса ("" — нет): при нём прямые пути идут первыми в гонке
}

type chn struct {
	cfg   *api.Config
	sb    api.Singbox
	agent api.AgentHost
	log   api.Logger
	tr    api.Traces
	o     Options
	sv    api.Server
	signr ssh.Signer
	hkey  ssh.PublicKey

	mu       sync.Mutex
	st       api.ChannelState
	client   *ssh.Client // current connection (nil unless connected)
	subs     map[int]chan api.ChannelState
	subSeq   int
	rank     []string // итог последнего замера путей (победитель первым)
	cancel   context.CancelFunc
	done     chan struct{}
	started  bool
	kick     chan struct{}              // ForcePath: drop the current ssh
	wake     chan struct{}              // Wake: sing-box получен/Ready — будит ожидание после лимита неудач
	demand   chan struct{}              // Demand: входящий запрос к локальному входу при down — одна попытка
	demandAt time.Time                  // debounce B
	netWake  chan struct{}              // NetChanged: будит только паузу между кругами; живую сессию не рвёт (иначе устаревший сигнал обрывает up)
	rports   rportInfo                  // диапазон и постоянный порт ПК: ответ сервера (ra-lab evict) или значения по умолчанию
	handover chan struct{}              // запрос «поднять новую сессию, затем закрыть старую»
	ulEvent  chan struct{}              // событие «сеть под каналом изменилась» для проверки
	aliveFn  func(context.Context) bool // тест: подмена sessionAlive
	probeFn  func(context.Context) bool // тест: подмена probePath
	sbEvent  chan struct{}              // ошибка соединения в журнале sing-box: одиночная проверка сессии
	reg      registry                   // живые ssh-соединения (счётчик, уборка)

	sessCancel context.CancelFunc // отмена текущей попытки/сессии (смена сети)
	underlayAt time.Time          // последняя смена сети под живой сессией (для этапа B)
	netPending bool               // смена сети: следующий круг — с начала списка путей

	measureFn   func(names []string) map[string]int // подмена замера в тестах
	wantMeasure bool                                // следующая сессия на chan начинается с замера путей
	mgate       *hsGate                             // общие ворота замера: один путь за раз на весь канал
	racing      int32                               // >0: идёт гонка путей (замер не стартует)
	measuring   int32                               // 1: замер идёт (повторные события схлопываются)
	pendingPick string                              // путь, выбранный замером под живой сессией (для handover)

	pinName string         // закреплённый ForcePath путь (действует, пока pinned)
	lastMs  map[string]int // последний замер путей: подсказка порядка гонки; сбрасывается сменой сети

	bad    map[string]bool // путь → помечен нестабильным; снимается только событиями (clearBadAll/clearBadPath)
	losses map[string]int  // путь → число «подряд» keepalive-потерь долгих сессий; обнуляется теми же событиями
	pinned bool            // путь закреплён владельцем (ForcePath) до события: смена сети/Resume/ручное снятие

	busy       bool          // последний круг: сервер жив, но оборвал все рукопожатия (server-busy)
	powerGuard bool          // от Suspend до подтверждения связи после Resume: потери связи не метят путь плохим
	resEvent   chan struct{} // Resume при живой сессии: немедленная проверка живости
	flt        faultState    // имитация отказов (fault.go)

	hreq       *handoverReq                         // запрос перехода на прямой путь перед сменой режима нашего VPN (handover.go)
	directSess bool                                 // живая сессия поднята самим ядром (мимо sing-box)
	directFn   func(context.Context) (*conn, error) // тест: подмена прямого дозвона
}

// New validates the configuration (strict hostKey is mandatory) and builds the channel.
func New(cfg *api.Config, sb api.Singbox, agent api.AgentHost, log api.Logger, tr api.Traces, o Options) (api.Channel, error) {
	if cfg == nil || len(cfg.Servers) == 0 {
		return nil, errors.New("channel: no-server")
	}
	if agent == nil || log == nil {
		return nil, errors.New("channel: missing-dependency")
	}
	if !pcName.MatchString(o.PC) {
		return nil, errors.New("channel: bad-pc-name")
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = 15 * time.Second
	}
	if o.Keepalive <= 0 {
		o.Keepalive = 3 * time.Second
	}
	if o.Version == "" {
		o.Version = "go-dev"
	}
	sv := cfg.Servers[0]
	signer, err := ssh.ParsePrivateKey(sv.Key)
	if err != nil {
		return nil, errors.New("channel: bad-key")
	}
	hk, err := parseHostKey(sv.HostKey)
	if err != nil {
		return nil, err
	}
	c := &chn{cfg: cfg, sb: sb, agent: agent, log: log.With("channel"), tr: tr, o: o, sv: sv, signr: signer, hkey: hk,
		subs: map[int]chan api.ChannelState{}, kick: make(chan struct{}, 1), demand: make(chan struct{}, 1), wake: make(chan struct{}, 1), netWake: make(chan struct{}, 1),
		handover: make(chan struct{}, 1), ulEvent: make(chan struct{}, 1), resEvent: make(chan struct{}, 1), sbEvent: make(chan struct{}, 1)}
	c.st = api.ChannelState{State: "waiting", Since: time.Now()}
	c.log.Secret(agent.Token())
	return c, nil
}

func parseHostKey(s string) (ssh.PublicKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("channel: hostkey-missing")
	}
	if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(s)); err == nil {
		return k, nil
	}
	f := strings.Fields(s) // known_hosts form: "<host> <type> <base64>"
	if len(f) >= 3 {
		if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(f[1] + " " + f[2])); err == nil {
			return k, nil
		}
	}
	return nil, errors.New("channel: hostkey-invalid")
}

func (c *chn) Name() string { return "channel" }

func (c *chn) Status() map[string]any {
	s := c.State()
	return map[string]any{"state": s.State, "path": s.Path, "reason": s.Reason, "since": s.Since, "session": s.Session, "sessions": c.Sessions()}
}

func (c *chn) State() api.ChannelState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

func (c *chn) Subscribe() (<-chan api.ChannelState, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan api.ChannelState, 8)
	id := c.subSeq
	c.subSeq++
	c.subs[id] = ch
	ch <- c.st
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if _, ok := c.subs[id]; ok {
			delete(c.subs, id)
			close(ch)
		}
	}
}

// set publishes a new state; a slow subscriber loses its oldest item, never blocks the channel.
func (c *chn) set(state, path, reason string, up bool) { c.setEnd(state, path, reason, up, false) }

// setEnd — set с признаком «круг по путям закончился неудачей» (источник тревоги server-down).
func (c *chn) setEnd(state, path, reason string, up, end bool) {
	c.mu.Lock()
	busy := c.busy && end
	if state == c.st.State && reason == c.st.Reason && path == c.st.Path && !up && end == c.st.RoundEnd && busy == c.st.Busy {
		c.mu.Unlock()
		c.log.Info("state-repeat", "state", state, "via", path, "reason", reason)
		return
	}
	n := c.st.Session
	if up {
		n++
		c.powerGuard = false // связь снова подтверждена
	}
	c.st = api.ChannelState{State: state, Path: path, Reason: reason, Since: time.Now(), Session: n, RoundEnd: end, Busy: busy}
	st := c.st
	for _, ch := range c.subs {
		for {
			select {
			case ch <- st:
			default:
				select {
				case <-ch:
					continue
				default:
				}
			}
			break
		}
	}
	c.mu.Unlock()
	c.log.Info("state", "state", state, "via", path, "reason", reason, "session", st.Session)
}

func (c *chn) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return errors.New("channel: already-started")
	}
	c.started = true
	if c.o.Mode.NoChannel {
		c.mu.Unlock()
		c.set("waiting", "", "no-channel", false)
		return nil
	}
	rc, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c.cancel, c.done = cancel, make(chan struct{})
	c.mu.Unlock()
	go c.loop(rc)
	go c.verifier(rc)
	go c.sbWatcher(rc.Done(), func() bool { return c.sessionAlive(rc) })
	return nil
}

func (c *chn) Stop(ctx context.Context) error {
	c.mu.Lock()
	cancel, done, cl := c.cancel, c.done, c.client
	c.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	if cl != nil {
		_ = cl.Close()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.set("waiting", "", "stopped", false)
	return nil
}

func (c *chn) loop(ctx context.Context) {
	defer close(c.done)
	fails := 0
	busyDelay := busyBackoffBase
	first := true
	sw := &sweep{failed: map[string]string{}, mismatch: map[string]bool{}}
	round := 0
	for ctx.Err() == nil {
		round++
		c.log.Info("attempt", "round", round, "fails", fails, "first", first)
		c.set("connecting", "", c.takeNetReason(), false)
		sctx, scancel := context.WithCancel(ctx)
		c.mu.Lock()
		c.sessCancel = scancel
		c.mu.Unlock()
		sessStart := time.Now()
		path, err := c.session(sctx, first)
		scancel()
		first = false
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.log.Info("attempt-result", "round", round, "via", path, "ok", false, "err", err.Error())
		} else {
			c.log.Info("attempt-result", "round", round, "via", path, "ok", true, "err", "closed")
		}
		if c.consumeNetPending() { // сеть сменилась: старые отказы не в счёт, идём с начала списка без паузы
			fails = 0
			sw.reset()
			c.log.Info("pause", "ms", 0, "why", "net-changed: новый круг без паузы")
			select {
			case <-c.kick:
			default:
			}
			select {
			case <-c.netWake:
			default:
			}
			c.selectFirst()
			c.setWantMeasure()
			c.set("connecting", "", reasonNetChanged, false)
			continue
		}
		reason := "closed"
		if err != nil {
			reason = err.Error()
		}
		wasUp := path != "" && errors.Is(err, errWasUp)
		if wasUp {
			fails = 0
			sw.reset()
			if strings.Contains(reason, "keepalive") {
				c.failoverUnstable(path, time.Since(sessStart))
			}
			c.setWantMeasure() // обрыв сессии — событие для замера
		} else {
			fails++
		}
		mism := !wasUp && isHostKeyMismatch(err)
		if mism {
			reason = reasonIntercepted
			if d := mismatchDetail(err); d != "" {
				reason += ": " + d
			}
		}
		if !wasUp && path != "" {
			sw.failed[path], sw.mismatch[path] = reason, mism
		}
		// Следующий путь по рангу, если ошибка случилась до связи и пути ещё есть.
		if next, all := c.nextPath(ctx, sw); !wasUp && path != "" && next != "" {
			c.set("down", path, reason, false)
			c.log.Info("path-next", "from", path, "to", next)
			if c.selectPath(next) == nil {
				c.log.Info("pause", "ms", 0, "why", "следующий путь по рангу без паузы")
				continue // без паузы: идём дальше по рангу
			}
		} else if !wasUp && mism && all {
			// Отпечаток не совпал на ВСЕХ путях: подмена/устаревший конфиг, ожиданием не пройдёт.
			reason = "host key mismatch: на всех путях отпечаток сервера не совпал с конфигом (" + strings.TrimPrefix(mismatchDetail(err), "") + ")"
		}
		if !wasUp {
			sw.reset() // круг по путям закончен — новый круг после паузы
		}
		c.setEnd("down", path, reason, false, !wasUp)
		if c.isBusy() && !wasUp {
			// Сервер перегружен: пауза по событию с дедлайном-страховкой (рост 5→60 с), будится сетью/kick/спросом/Wake.
			fails = 0
			c.log.Info("busy-pause", "ms", busyDelay.Milliseconds(), "why", reason)
			if !c.waitBusy(ctx, busyDelay) {
				return
			}
			busyDelay = min(busyDelay*2, busyBackoffMax)
			continue
		}
		busyDelay = busyBackoffBase
		if fails <= maxFailRounds {
			// Первые повторы — сразу (событие: обрыв/неудача круга); каждая попытка сама ограничена тайм-аутом dial.
			c.log.Info("retry", "fails", fails, "why", reason)
			select {
			case <-ctx.Done():
				return
			default:
			}
			continue
		}
		// Лимит неудач: состояние error с причиной, дальше ждём только событие (смена сети, kick, действие пользователя).
		reason = fmt.Sprintf("ошибка: %d кругов неудач подряд, жду события (смена сети/повтор): %s", fails, reason)
		c.setEnd("down", path, reason, false, !wasUp)
		c.log.Error("channel-error", "fails", fails, "why", reason)
		select { // сбросить устаревший спрос: нужен только пришедший во время ожидания
		case <-c.demand:
		default:
		}
		if !c.waitEvent(ctx) {
			return
		}
		fails = 0
	}
}

// Пауза между кругами при перегрузке сервера: дедлайн-страховка растёт от base до max; раньше будится событием.
var (
	busyBackoffBase = 5 * time.Second
	busyBackoffMax  = 60 * time.Second
)

// waitBusy — ждёт события (смена сети, kick, спрос, Wake) или дедлайна d. false — ctx закрыт.
func (c *chn) waitBusy(ctx context.Context, d time.Duration) bool {
	// timer-ok: A дедлайн паузы при перегрузке сервера (5→60 с), события будят раньше
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-c.netWake:
		c.log.Info("pause-end", "by", "net-wake")
		c.setBusy(false) // новая сеть — круг с чистого листа
	case <-c.kick:
		c.log.Info("pause-end", "by", "kick")
	case <-c.demand:
		c.log.Info("pause-end", "by", "demand")
	case <-c.wake:
		c.log.Info("pause-end", "by", "wake")
	case <-t.C:
		c.log.Info("pause-end", "by", "deadline")
	}
	return true
}

// waitEvent — ожидание после лимита неудач: только события (смена сети, kick, спрос, Wake от sing-box). false — ctx закрыт.
func (c *chn) waitEvent(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-c.netWake:
		c.log.Info("pause-end", "by", "net-wake")
	case <-c.kick:
		c.log.Info("pause-end", "by", "kick")
	case <-c.demand:
		c.log.Info("pause-end", "by", "demand")
	case <-c.wake:
		c.log.Info("pause-end", "by", "wake")
	}
	return true
}

// Wake — событие «появилось то, чего не хватало»: sing-box получен/стал Ready/перезапущен. Будит ожидание после лимита
// неудач (не теряется, если пришло раньше ожидания; без debounce). Не блокирует.
func (c *chn) Wake(why string) {
	c.log.Info("wake", "why", why)
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// NetChanged: сеть сменилась (вызывается после перенастройки sing-box). Текущая попытка/сессия обрывается,
// круг путей начинается с первого по рангу, без паузы. Закреплённый путь (ForcePath) не сбрасывается.
func (c *chn) NetChanged() {
	c.mu.Lock()
	cancel := c.sessCancel
	if !c.started || c.cancel == nil {
		c.mu.Unlock()
		return
	}
	c.netPending = true
	c.clearBadAllLocked() // событие: метки плохих путей и закрепление не переживают смену сети
	c.lastMs = nil        // замер прежней сети не подсказка для новой
	st := c.st
	c.mu.Unlock()
	c.log.Info("net-changed", "session", st.Session, "state", st.State)
	c.set("connecting", st.Path, reasonNetChanged, false)
	if cancel != nil {
		cancel()
	}
	select { // разбудить паузу между кругами
	case c.netWake <- struct{}{}:
	default:
	}
}

// Underlay: сеть под каналом изменилась (физическая сеть, чужой VPN, старт/стоп нашего VPN). Канал — слой поверх сети,
// поэтому живая сессия НЕ рвётся (проверка и переключение — следующий этап). Если сессия не up — как NetChanged:
// сразу новый круг путей.
func (c *chn) Underlay() {
	c.mu.Lock()
	c.clearBadAllLocked()
	c.lastMs = nil
	st := c.st
	started := c.started && c.cancel != nil
	if started && st.State == "up" {
		c.underlayAt = time.Now()
		c.mu.Unlock()
		c.remeasureLive()
		c.log.Info("underlay-changed", "session", st.Session, "state", st.State)
		select {
		case c.ulEvent <- struct{}{}:
		default:
		}
		return
	}
	c.mu.Unlock()
	c.log.Info("underlay-changed", "session", st.Session, "state", st.State, "action", "net-changed")
	c.NetChanged()
}

// UnderlayOwn: сеть под каналом изменилась по нашему действию (остановили свой VPN). Живая сессия — обычная проверка (Underlay).
// Идущую попытку подключения не обрываем: она уже идёт по нынешнему состоянию сети, сброс только терял секунды.
func (c *chn) UnderlayOwn() {
	c.mu.Lock()
	up := c.started && c.cancel != nil && c.st.State == "up"
	st := c.st
	c.mu.Unlock()
	if up {
		c.Underlay()
		return
	}
	c.log.Info("underlay-own", "session", st.Session, "state", st.State, "action", "none")
}

func (c *chn) takeNetReason() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.netPending {
		return reasonNetChanged
	}
	return ""
}

func (c *chn) consumeNetPending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.netPending
	c.netPending = false
	return p
}

// selectFirst — выбрать первый по рангу путь селектора (если не закреплён другой).
func (c *chn) selectFirst() {
	if c.sb == nil || c.o.Mode.NoSingbox {
		return
	}
	c.mu.Lock()
	pinned := c.pinned
	c.mu.Unlock()
	if names := c.sb.PathNames(); !pinned && len(names) > 0 {
		_ = c.selectPath(c.firstGood(names))
	}
}

// Нестабильные пути: keepalive-потеря на сессии короче unstableUptime (длительность — измерение, не таймер) либо вторая
// потеря подряд помечает путь плохим. Метка снимается СОБЫТИЯМИ: NetChanged, Resume, смена подложки (Underlay),
// успешное подключение по пути (clearBadPath). По времени метки не забываются.
const unstableUptime = 2 * time.Minute

// clearBadAllLocked — событие смены сети/подложки/пробуждения: все метки и счётчики потерь обнуляются, закрепление снимается.
func (c *chn) clearBadAllLocked() {
	c.bad, c.losses, c.pinned = nil, nil, false
}

func (c *chn) clearBadAll() {
	c.mu.Lock()
	c.clearBadAllLocked()
	c.mu.Unlock()
}

// clearBadPath — путь подключился успешно: метка снята.
func (c *chn) clearBadPath(n string) {
	c.mu.Lock()
	delete(c.bad, n)
	c.mu.Unlock()
}

// firstGood — первый по рангу путь без пометки «плохой»; все плохие — первый по рангу.
func (c *chn) firstGood(names []string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range names {
		if !c.bad[n] {
			return n
		}
	}
	return names[0]
}

// noteKeepaliveLoss учитывает потерю связи по keepalive; true — путь только что помечен плохим.
func (c *chn) noteKeepaliveLoss(path string, uptime time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.powerGuard { // потеря связи из-за сна — не вина пути
		c.log.Info("path-loss-ignored", "path", path, "why", "сон/пробуждение")
		return false
	}
	if c.bad == nil {
		c.bad, c.losses = map[string]bool{}, map[string]int{}
	}
	c.losses[path]++
	if uptime >= unstableUptime && c.losses[path] < 2 {
		return false
	}
	c.bad[path] = true
	delete(c.losses, path)
	return true
}

// failoverUnstable: после keepalive-потери, если путь признан нестабильным, переключает селектор на следующий хороший.
func (c *chn) failoverUnstable(path string, uptime time.Duration) {
	if c.sb == nil || c.o.Mode.NoSingbox || path == "" {
		return
	}
	if !c.noteKeepaliveLoss(path, uptime) {
		return
	}
	c.mu.Lock()
	pinned := c.pinned
	c.mu.Unlock()
	names := c.sb.PathNames()
	if pinned || len(names) < 2 {
		return
	}
	next := ""
	c.mu.Lock()
	for _, n := range names {
		if n != path && !c.bad[n] {
			next = n
			break
		}
	}
	c.mu.Unlock()
	if next == "" {
		return
	}
	c.log.Warn("path-unstable", "path", path, "to", next, "uptime_s", int(uptime.Seconds()),
		"msg", "путь "+path+" нестабилен, перехожу на "+next)
	_ = c.selectPath(next)
}

const reasonIntercepted = "отпечаток не совпал — путь перехвачен"

// sweep — пройденные в этом круге пути: имя → причина отказа; mismatch — отказ из-за отпечатка.
type sweep struct {
	failed   map[string]string
	mismatch map[string]bool
}

func (s *sweep) reset() {
	clear(s.failed)
	clear(s.mismatch)
}

func isHostKeyMismatch(err error) bool {
	return err != nil && strings.Contains(err.Error(), "host key mismatch")
}

// nextPath — первый ещё не пробованный путь селектора по рангу; all — все пути круга пробованы и все с чужим отпечатком.
func (c *chn) nextPath(ctx context.Context, sw *sweep) (next string, all bool) {
	if c.sb == nil || c.o.Mode.NoSingbox {
		return "", len(sw.failed) > 0 && len(sw.mismatch) == len(sw.failed) && allTrue(sw.mismatch)
	}
	c.mu.Lock()
	pinned := c.pinned
	c.mu.Unlock()
	names := c.sb.PathNames()
	if pinned || len(names) == 0 {
		return "", false
	}
	for _, n := range names {
		if _, tried := sw.failed[n]; !tried {
			return n, false
		}
	}
	return "", allTrue(sw.mismatch)
}

func allTrue(m map[string]bool) bool {
	for _, v := range m {
		if !v {
			return false
		}
	}
	return len(m) > 0
}

// selectPath переключает селектор chan на путь name (без закрепления).
func (c *chn) selectPath(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.sb.Clash(ctx, "PUT", "/proxies/chan", map[string]string{"name": name}, nil)
}

// pathLabel — имя пути для событий: у sing-box это текущий выбор селектора chan, иначе ssh-direct.
func (c *chn) pathLabel(base string) string {
	if base != "chan" || c.sb == nil {
		return base
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var g struct {
		Now string `json:"now"`
	}
	if err := c.sb.Clash(ctx, "GET", "/proxies/chan", nil, &g); err != nil || g.Now == "" {
		return base
	}
	return g.Now
}

var errWasUp = errors.New("connection lost")

func (c *chn) pickPath(ctx context.Context, first bool) (string, string) {
	direct := net.JoinHostPort(c.sv.Host, strconv.Itoa(c.sv.Port))
	if c.o.Mode.NoSingbox || c.sb == nil {
		return "ssh-direct", direct
	}
	select {
	case <-c.sb.Ready():
		return "chan", c.sb.ChanAddr()
	default:
	}
	c.log.Info("sb-wait", "timeout_s", int(sbWait.Seconds()))
	t0 := time.Now()
	select { // sing-box перезапускается (смена сети/падение): ждём его событие Ready, не опрашиваем
	case <-c.sb.Ready():
		c.log.Info("sb-ready", "waited_ms", time.Since(t0).Milliseconds())
		return "chan", c.sb.ChanAddr()
	// timer-ok: A дедлайн ожидания события Ready sing-box
	case <-time.After(sbWait):
		c.log.Warn("fallback-ssh-direct", "waited_ms", time.Since(t0).Milliseconds(), "why", "sing-box не стал Ready за отведённое время")
		return "ssh-direct", direct
	case <-ctx.Done():
		c.log.Info("sb-wait-cancel", "waited_ms", time.Since(t0).Milliseconds())
		return "", ""
	}
}

func (c *chn) dial(ctx context.Context, addr string) (*ssh.Client, *activityConn, error) {
	return c.dialG(ctx, addr, nil, 0)
}

// dialG — dial с воротами: слот берётся ДО TCP (при N путях к одному sshd одновременно открыто не больше K
// неаутентифицированных соединений), освобождается после рукопожатия или ошибки (g=nil — без ворот).
func (c *chn) dialG(ctx context.Context, addr string, g *hsGate, idx int) (*ssh.Client, *activityConn, error) {
	if g != nil {
		rel, gerr := g.acquire(ctx, idx)
		if gerr != nil {
			return nil, nil, gerr
		}
		defer rel()
	}
	d := net.Dialer{Timeout: c.o.DialTimeout}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		if g != nil {
			g.unbegin() // до SSH не дошли: в «начатые рукопожатия» (признак server-busy) не входит
		}
		return nil, nil, &tcpError{err}
	}
	done := make(chan struct{})
	defer close(done)
	go func() { // отмена (проигравший гонки, смена сети) обрывает рукопожатие сразу, а не по таймауту
		select {
		case <-ctx.Done():
			_ = raw.Close()
		case <-done:
		}
	}()
	ac := &activityConn{Conn: raw}
	ac.touch()
	conf := &ssh.ClientConfig{
		User:            c.sv.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(c.signr)},
		HostKeyCallback: c.checkHostKey,
		// Сервер держит ключи нескольких типов (ed25519, ecdsa, rsa); без этого клиент Go сначала просит ecdsa/rsa и
		// получает «чужой» ключ, хотя в конфиге закреплён другой тип. Просим тот тип, что закреплён: строгость не слабеет.
		HostKeyAlgorithms: hostKeyAlgos(c.hkey),
		Timeout:           c.o.DialTimeout,
	}
	if g != nil {
		// timer-ok: A дедлайн одного рукопожатия под воротами — зависший путь не держит слот дольше
		hold := time.AfterFunc(raceHandshakeCap, func() { _ = raw.Close() })
		defer hold.Stop()
	}
	_ = raw.SetDeadline(time.Now().Add(c.o.DialTimeout))
	cc, chans, reqs, err := ssh.NewClientConn(ac, c.sv.Host, conf)
	if err != nil {
		_ = raw.Close()
		return nil, nil, &sshStageError{err}
	}
	_ = raw.SetDeadline(time.Time{})
	return ssh.NewClient(cc, chans, reqs), ac, nil
}

// tcpError — не удалось даже открыть TCP до входа sing-box/сервера (до SSH).
type tcpError struct{ err error }

func (e *tcpError) Error() string { return "dial: " + e.err.Error() }
func (e *tcpError) Unwrap() error { return e.err }

// sshStageError — отказ уже на этапе SSH-рукопожатия (TCP до входа был): признак для server-busy.
type sshStageError struct{ err error }

func (e *sshStageError) Error() string { return "ssh: " + e.err.Error() }
func (e *sshStageError) Unwrap() error { return e.err }

func (c *chn) checkHostKey(_ string, _ net.Addr, key ssh.PublicKey) error {
	if !bytes.Equal(key.Marshal(), c.hkey.Marshal()) {
		return &hostKeyError{want: ssh.FingerprintSHA256(c.hkey), got: ssh.FingerprintSHA256(key), gotType: key.Type()}
	}
	return nil
}

// hostKeyError — отпечатки публичные (не секрет): их видно в журнале и на странице.
type hostKeyError struct{ want, got, gotType string }

func (e *hostKeyError) Error() string {
	return fmt.Sprintf("host key mismatch: ожидался %s, получен %s (%s)", e.want, e.got, e.gotType)
}

func hostKeyAlgos(k ssh.PublicKey) []string {
	switch k.Type() {
	case ssh.KeyAlgoRSA:
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	default:
		return []string{k.Type()}
	}
}

// mismatchDetail — «ожидался …, получен …» из ошибки подключения ("" — если это не mismatch).
func mismatchDetail(err error) string {
	var he *hostKeyError
	if errors.As(err, &he) {
		return fmt.Sprintf("ожидался %s, получен %s (%s)", he.want, he.got, he.gotType)
	}
	return ""
}

type activityConn struct {
	net.Conn
	last atomic.Int64
}

func (a *activityConn) touch() { a.last.Store(time.Now().UnixNano()) }
func (a *activityConn) Read(p []byte) (int, error) {
	n, err := a.Conn.Read(p)
	if n > 0 {
		a.touch()
	}
	return n, err
}
func (a *activityConn) idle() time.Duration { return time.Since(time.Unix(0, a.last.Load())) }

// keepalive: ServerAliveInterval x CountMax. A probe is sent only when the link is silent;
// this is a liveness protocol of the ssh link, not state polling.
func (c *chn) keepalive(ctx context.Context, cl *ssh.Client, ac *activityConn, dead chan<- struct{}) {
	t := time.NewTicker(c.o.Keepalive) // timer-ok: EXCEPTION-OWNER 29.11 SSH keepalive
	defer t.Stop()
	miss := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if ac.idle() < c.o.Keepalive {
			miss = 0
			continue
		}
		res := make(chan error, 1)
		t0 := time.Now()
		go func() { _, _, err := cl.SendRequest("keepalive@openssh.com", true, nil); res <- err }()
		select {
		case err := <-res:
			if err != nil {
				close(dead)
				return
			}
			miss = 0
			c.noteLiveRTT(time.Since(t0))
		case <-time.After(c.o.Keepalive): // timer-ok: EXCEPTION-OWNER 29.11 SSH keepalive
			if miss++; miss >= 3 {
				close(dead)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// rportInfo — диапазон обратных портов сервера и постоянный порт этого ПК (pref). Диапазон и лимит задаёт сервер (settings.json ra-lab).
type rportInfo struct{ first, count, pref int }

// defaultRports — пока сервер не ответил (старая версия ra-lab без evict): прежний диапазон, порт ПК детерминирован от имени.
func defaultRports(pc string) rportInfo {
	return rportInfo{first: rportFirst, count: rportCount, pref: rportFirst + int(crc32.ChecksumIEEE([]byte(pc))%uint32(rportCount))}
}

// parseRports читает строку "RALAB-RPORTS <первый> <число> <порт ПК>"; ok=false — строки нет или она неверна.
func parseRports(out string) (rportInfo, bool) {
	for _, ln := range strings.Split(out, "\n") {
		f := strings.Fields(ln)
		if len(f) != 4 || f[0] != "RALAB-RPORTS" {
			continue
		}
		first, e1 := strconv.Atoi(f[1])
		count, e2 := strconv.Atoi(f[2])
		pref, e3 := strconv.Atoi(f[3])
		if e1 != nil || e2 != nil || e3 != nil || count < 1 || first < 1024 || first+count > 65536 || pref < first || pref >= first+count {
			return rportInfo{}, false
		}
		return rportInfo{first, count, pref}, true
	}
	return rportInfo{}, false
}

// errForwardDenied — x/crypto/ssh так отвечает, когда сервер отказал в tcpip-forward (порт занят и т. п.).
func isForwardDenied(err error) bool {
	return err != nil && strings.Contains(err.Error(), "request denied by peer")
}

// listenRports занимает порт на сервере: сначала постоянный порт ПК, при отказе — следующие по кругу. Любая другая ошибка
// (обрыв соединения) — сразу наружу, а не перебор всего диапазона. Исчерпание диапазона — понятная ошибка с числами.
func listenRports(pc string, ri rportInfo, lis func(addr string) (net.Listener, error)) (net.Listener, int, error) {
	var last error
	for i := 0; i < ri.count; i++ {
		port := ri.first + (ri.pref-ri.first+i)%ri.count
		l, err := lis(fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return l, port, nil
		}
		if !isForwardDenied(err) {
			return nil, 0, fmt.Errorf("rport: соединение потеряно при запросе порта %d: %w", port, err)
		}
		last = err
	}
	return nil, 0, fmt.Errorf("rport: свободных портов нет: все %d портов %d-%d заняты другими сессиями (ПК %s); расширьте rportFirst/rportCount в settings.json ra-lab на сервере: %w", ri.count, ri.first, ri.first+ri.count-1, pc, last)
}

func (c *chn) listen(cl *ssh.Client) (net.Listener, int, error) {
	ri := c.rports
	if ri.count == 0 {
		ri = defaultRports(c.o.PC)
	}
	return listenRports(c.o.PC, ri, func(addr string) (net.Listener, error) { return cl.Listen("tcp", addr) })
}

func nonce() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// conn — одно ssh-соединение канала со всем, что к нему привязано (rport-слушатель, серверная сессия, keepalive).
type conn struct {
	cl       *ssh.Client
	stop     context.CancelFunc
	connLost chan struct{}
	dead     chan struct{}
	waitSess chan error
	closers  []func()
	born     time.Time
	direct   bool // поднята самим ядром, не через sing-box
	owner    *chn
	once     sync.Once
}

func (k *conn) close() {
	k.once.Do(k.closeOnce)
}

func (k *conn) closeOnce() {
	if k.owner != nil {
		defer k.owner.unregister(k)
	}
	k.stop()
	for i := len(k.closers) - 1; i >= 0; i-- {
		k.closers[i]()
	}
	_ = k.cl.Close()
}

// connect поднимает соединение до RALAB-CHANNEL-UP. Ничего не публикует (c.client, состояние) — это делает вызывающий.
// При каждом подключении снимаются прежние серверные сессии этого ПК («последняя побеждает»).
func (c *chn) connect(ctx context.Context, path, addr string) (*conn, error) {
	if err := c.faultErr(path); err != nil {
		c.log.Warn("dial-fail", "via", path, "addr", addr, "err", err.Error())
		return nil, err
	}
	cl, ac, err := c.dial(ctx, addr)
	if err != nil {
		c.log.Warn("dial-fail", "via", path, "addr", addr, "err", err.Error())
		return nil, err
	}
	return c.establish(ctx, path, cl, ac)
}

// establish — продолжение после SSH-рукопожатия: сессия, обратный порт, проба/claim до RALAB-CHANNEL-UP.
func (c *chn) establish(ctx context.Context, path string, cl *ssh.Client, ac *activityConn) (*conn, error) {
	var err error
	sctx, stop := context.WithCancel(ctx)
	k := &conn{cl: cl, stop: stop, connLost: make(chan struct{}), dead: make(chan struct{})}
	c.register(k)
	fail := func(err error) (*conn, error) { k.close(); return nil, err }
	go c.keepalive(sctx, cl, ac, k.dead)
	go func() { _ = cl.Wait(); close(k.connLost) }()
	go func() { // external close (Stop) or keepalive death drops the connection
		select {
		case <-k.dead:
		case <-ctx.Done():
		case <-sctx.Done():
			return
		}
		_ = cl.Close()
	}()

	if c.current() == nil { // handover (своя живая сессия есть): сервер не трогаем, старую закроет клиент после подъёма новой
		c.cleanStale(cl)
	}
	l, rport, err := c.listen(cl)
	if err != nil {
		return fail(err)
	}
	k.closers = append(k.closers, func() { _ = l.Close() })
	c.agent.Serve(l) // the agent already serves before the server connects

	sess, err := cl.NewSession()
	if err != nil {
		return fail(fmt.Errorf("session: %w", err))
	}
	k.closers = append(k.closers, func() { _ = sess.Close() })
	stdin, err := sess.StdinPipe()
	if err != nil {
		return fail(err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	errw := c.log.Writer(api.StreamCore, "ra-lab")
	k.closers = append(k.closers, func() { _ = errw.Close() })
	sess.Stderr = errw
	n := nonce()
	cmd := fmt.Sprintf("~/.local/bin/ra-lab session --pc %s --nonce %s --port %d --version go-%s", c.o.PC, n, rport, shq(strings.TrimPrefix(c.o.Version, "go-")))
	if c.o.Rollback != "" {
		cmd += " --rollback " + shq(c.o.Rollback)
	}
	if err = sess.Start(cmd); err != nil {
		return fail(fmt.Errorf("exec: %w", err))
	}
	upCh := make(chan error, 1)
	go func() { upCh <- c.handshake(bufio.NewReaderSize(stdout, 1<<16), stdin, n, rport) }()
	select {
	case err = <-upCh:
		if err != nil {
			c.log.Warn("handshake-fail", "via", path, "err", err.Error())
			return fail(err)
		}
	// timer-ok: A дедлайн подъёма сессии
	case <-time.After(upTimeout):
		c.log.Warn("handshake-fail", "via", path, "err", "timeout")
		return fail(errors.New("handshake: timeout"))
	case <-k.connLost:
		return fail(errors.New("handshake: connection lost"))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	k.waitSess = make(chan error, 1)
	go func() { k.waitSess <- sess.Wait() }()
	c.log.Info("up", "rport", rport, "via", path)
	return k, nil
}

func (c *chn) setClient(cl *ssh.Client) {
	c.mu.Lock()
	c.client = cl
	c.mu.Unlock()
}

// session runs one connection until it is lost. Returns the path and the reason.
// Пока сессия up, по запросу handover (сеть устоялась, а сессия мертва) сначала поднимается новая, затем закрывается старая.
func (c *chn) session(ctx context.Context, first bool) (string, error) {
	k, path, err := c.acquire(ctx, first, false, "")
	if err != nil || k == nil {
		if err == nil {
			err = ctx.Err()
		}
		return path, err
	}
	defer func() {
		c.setClient(nil)
		k.close()
	}()
	c.setClient(k.cl)
	c.setDirect(k.direct)
	c.set("up", path, "", true)
	for {
		select { // block on events: connection lost, session end, forced switch, handover, stop
		case <-k.connLost:
			select {
			case <-k.dead:
				return path, fmt.Errorf("%w: keepalive", errWasUp)
			default:
				return path, fmt.Errorf("%w: closed", errWasUp)
			}
		case <-k.waitSess:
			return path, fmt.Errorf("%w: server session ended", errWasUp)
		case <-c.kick:
			return path, fmt.Errorf("%w: path switch", errWasUp)
		case <-c.flt.events():
			if c.faultBlocked(path) {
				return path, fmt.Errorf("%w: fault-injected", errWasUp)
			}
		case <-c.handover:
			if rq := c.takeHandoverReq(); rq != nil { // переход на прямой путь перед сменой нашего VPN
				nk, herr := c.connectDirect(rq.ctx)
				if herr != nil {
					c.log.Warn("handover-fail", "via", "ssh-direct", "err", herr.Error())
					rq.done <- false
					continue
				}
				c.setClient(nk.cl)
				c.setDirect(true)
				old, oldPath := k, path
				k, path = nk, "ssh-direct"
				old.close()
				c.set("up", path, "", true)
				c.log.Info("handover-done", "via", path)
				c.logSwitch(oldPath, path, "vpn-handover")
				rq.done <- true
				continue
			}
			pend := c.takePending()
			if c.racer() == nil { // без входов по путям — прежний порядок: выбор в селекторе chan
				if pend != "" {
					_ = c.selectPath(pend)
				} else if c.selectBest(path) == "" {
					c.selectFirst()
				}
			}
			nk, np, err := c.acquire(ctx, false, true, pend)
			if err != nil || nk == nil {
				if err == nil {
					return path, ctx.Err()
				}
				c.log.Warn("handover-fail", "via", np, "err", err.Error())
				continue // старая сессия остаётся; если она мертва — её закроет keepalive/connLost
			}
			c.setClient(nk.cl)
			old, oldPath := k, path
			k, path = nk, np
			old.close() // старая сессия закрывается только после подъёма новой
			c.set("up", path, "", true)
			c.log.Info("handover-done", "via", path)
			c.logSwitch(oldPath, path, "handover")
		case <-ctx.Done():
			return path, ctx.Err()
		}
	}
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// handshake: RALAB-PROBE1 -> RALAB-UP1 -> CLAIM + token -> RALAB-CHANNEL-UP.
func (c *chn) handshake(r *bufio.Reader, w io.Writer, n string, rport int) error {
	line, err := r.ReadString('\n')
	if err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	if strings.TrimRight(line, "\r\n") != fmt.Sprintf("RALAB-PROBE1 %s %d", n, probeSize) {
		return errors.New("probe: bad header or nonce")
	}
	h := sha256.New()
	if _, err = io.CopyN(h, r, probeSize); err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	if line, err = r.ReadString('\n'); err != nil || strings.TrimRight(line, "\r\n") != "" {
		return errors.New("probe: no separator")
	}
	if line, err = r.ReadString('\n'); err != nil || strings.TrimRight(line, "\r\n") != "SHA256 "+hex.EncodeToString(h.Sum(nil)) {
		return errors.New("probe: sha mismatch down")
	}
	data := make([]byte, probeSize)
	_, _ = rand.Read(data)
	sum := sha256.Sum256(data)
	if _, err = w.Write(data); err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	if line, err = r.ReadString('\n'); err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	if strings.TrimRight(line, "\r\n") != fmt.Sprintf("RALAB-UP1 %s %s", n, hex.EncodeToString(sum[:])) {
		return errors.New("probe: sha mismatch up")
	}
	if _, err = io.WriteString(w, "CLAIM\n"+c.agent.Token()+"\n"); err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	for {
		if line, err = r.ReadString('\n'); err != nil {
			return fmt.Errorf("claim: %w", err)
		}
		switch {
		case strings.HasPrefix(line, "RALAB-CHANNEL-UP"):
			return nil
		case strings.HasPrefix(line, "RALAB-AGENT-FAIL"):
			return fmt.Errorf("agent-fail: %s", strings.TrimSpace(line))
		}
	}
}

// cleanStale закрывает на сервере прежние сессии этого ПК вместе с их sshd (порт освобождается сразу, по событию подключения,
// а не по ClientAlive) и узнаёт диапазон обратных портов. Старый ra-lab без evict: прежний pkill и диапазон по умолчанию.
func (c *chn) cleanStale(cl *ssh.Client) {
	// Только для имён v3 (-v3): иначе можно было бы снять живую сессию Лаборатории v2 того же ПК.
	if !strings.HasSuffix(c.o.PC, "-v3") {
		return
	}
	s, err := cl.NewSession()
	if err != nil {
		return
	}
	defer s.Close()
	var out bytes.Buffer
	s.Stdout = &out
	if err = s.Run("~/.local/bin/ra-lab evict --pc " + shq(c.o.PC)); err == nil {
		if ri, ok := parseRports(out.String()); ok {
			c.rports = ri
			c.log.Info("stale-clean", "pc", c.o.PC, "rports", fmt.Sprintf("%d+%d pref %d", ri.first, ri.count, ri.pref))
			return
		}
	}
	s2, err := cl.NewSession()
	if err != nil {
		return
	}
	defer s2.Close()
	pat := "[r]a-lab session --pc " + c.o.PC + " "
	_ = s2.Run("pkill -f -- " + shq(pat) + " || true")
	c.log.Info("stale-clean", "pc", c.o.PC, "mode", "pkill (ra-lab без evict)")
}

func (c *chn) current() *ssh.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

func (c *chn) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	cl := c.current()
	if cl == nil || c.State().State != "up" {
		return nil, errors.New("channel: not-up")
	}
	type res struct {
		conn net.Conn
		err  error
	}
	ch := make(chan res, 1)
	go func() { conn, err := cl.Dial(network, addr); ch <- res{conn, err} }()
	select {
	case r := <-ch:
		return r.conn, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.conn != nil {
				_ = r.conn.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

func (c *chn) Exec(ctx context.Context, cmd string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cl := c.current()
	if cl == nil || c.State().State != "up" {
		return -1, errors.New("channel: not-up")
	}
	s, err := cl.NewSession()
	if err != nil {
		return -1, err
	}
	defer s.Close()
	s.Stdin, s.Stdout, s.Stderr = stdin, stdout, stderr
	if err = s.Start(cmd); err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = s.Close()
		return -1, ctx.Err()
	}
	var ee *ssh.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		return ee.ExitStatus(), nil
	}
	return -1, err
}

// ForcePath selects the path in the sing-box selector "chan", pins it and drops ssh to reconnect.
func (c *chn) ForcePath(name string) error {
	if name == "" { // ручное снятие закрепления
		c.mu.Lock()
		c.pinned = false
		c.mu.Unlock()
		c.log.Info("force", "pin", "снято вручную")
		return nil
	}
	if c.sb == nil || c.o.Mode.NoSingbox {
		return errors.New("channel: no-singbox")
	}
	known := false
	for _, n := range c.sb.PathNames() {
		if n == name {
			known = true
		}
	}
	if !known {
		return errors.New("channel: unknown-path")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.sb.Clash(ctx, "PUT", "/proxies/chan", map[string]string{"name": name}, nil); err != nil {
		return fmt.Errorf("channel: select: %w", err)
	}
	c.mu.Lock()
	c.pinned = true // до события: смена сети/Resume/ручное снятие (ForcePath(""))
	c.pinName = name
	c.mu.Unlock()
	c.log.Info("force", "via", name, "pin", "до события")
	select {
	case c.kick <- struct{}{}:
	default:
	}
	return nil
}

func (c *chn) setWantMeasure() {
	c.mu.Lock()
	c.wantMeasure = true
	c.mu.Unlock()
}

// takeWantMeasure — нужен ли замер перед этой сессией: старт канала (first) или отложенное событие.
func (c *chn) takeWantMeasure(first bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.wantMeasure || first
	c.wantMeasure = false
	return w
}

func (c *chn) takePending() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pendingPick
	c.pendingPick = ""
	return p
}

// demandDebounce — debounce B: пачка запросов к локальным входам даёт одну попытку.
const demandDebounce = time.Second

// Demand — событие «спрос»: кто-то обратился к локальному входу канала (forward, socks/mixed, Happier-порт), а канал не up.
// В состоянии down/ошибка будит ожидание после лимита неудач — одна попытка на пачку запросов. Не блокирует.
func (c *chn) Demand() {
	c.mu.Lock()
	if c.st.State == "up" || !c.started || time.Since(c.demandAt) < demandDebounce {
		c.mu.Unlock()
		return
	}
	c.demandAt = time.Now()
	c.mu.Unlock()
	select {
	case c.demand <- struct{}{}:
	default:
	}
}

// Suspend: ОС уходит в сон. С этого момента и до подтверждения связи после пробуждения потери keepalive и неудачи
// подключения не считаются виной пути (не path-unstable, не bad TTL). Событие, не таймер.
func (c *chn) Suspend() {
	c.mu.Lock()
	c.powerGuard = true
	st := c.st
	c.mu.Unlock()
	c.log.Info("power-suspend", "session", st.Session, "state", st.State)
}

// Resume: ОС проснулась. Живая сессия — немедленная проверка живости (verifier); не up — как смена сети: обрыв устаревшей
// попытки и новый круг без паузы (будит и ожидание между кругами).
func (c *chn) Resume() {
	c.mu.Lock()
	c.powerGuard = true // на случай пропущенного Suspend
	c.clearBadAllLocked()
	st := c.st
	up := c.started && c.cancel != nil && st.State == "up"
	c.mu.Unlock()
	c.log.Info("power-resume", "session", st.Session, "state", st.State)
	if up {
		select {
		case c.resEvent <- struct{}{}:
		default:
		}
		return
	}
	c.NetChanged()
}

// resumeVerify: сразу после пробуждения проверить живость сессии. Жива — охрана снимается; мертва — обычная проверка
// пути и handover (verifyOnce), охрана остаётся до подъёма новой сессии.
func (c *chn) resumeVerify(ctx context.Context) {
	if !c.isUp() {
		return
	}
	if c.sessionAlive(ctx) {
		c.mu.Lock()
		c.powerGuard = false
		c.mu.Unlock()
		c.log.Info("resume-verify", "result", "session-alive", "action", "none")
		return
	}
	c.log.Info("resume-verify", "result", "session-dead", "action", "underlay-verify")
	select {
	case c.ulEvent <- struct{}{}:
	default:
	}
}

// measureGate — одни ворота замера на chn (k=1): замер идёт строго по одному пути.
func (c *chn) measureGate() *hsGate {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mgate == nil {
		c.mgate = newHSGate(1)
	}
	return c.mgate
}

// startMeasure — замер путей в фоне ПОСЛЕ подъёма канала, по событию (старт, net-changed, обрыв), один раз:
// идёт гонка или сервер перегружен — не стартует (событие остаётся на следующий подъём); идущий замер схлопывает повтор.
func (c *chn) startMeasure(names []string) {
	if atomic.LoadInt32(&c.racing) > 0 || c.isBusy() {
		c.setWantMeasure()
		return
	}
	if !atomic.CompareAndSwapInt32(&c.measuring, 0, 1) {
		return
	}
	go func() {
		defer atomic.StoreInt32(&c.measuring, 0)
		c.measureBG(names)
	}()
}
