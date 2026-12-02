package channel

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Гонка путей (happy eyeballs). У sing-box на каждый путь свой локальный вход (PathAddr): канал открывает SSH по
// нескольким путям почти одновременно — следующий кандидат стартует через raceStagger после предыдущего или сразу, когда
// предыдущий отказал, — и берёт первое успешное SSH-рукопожатие; остальные отменяются. Только рукопожатие: серверную
// сессию (claim «последняя побеждает») поднимает победитель, проигравшие её не трогают.
var (
	raceStagger     = 250 * time.Millisecond
	raceMaxInflight = 32
	raceFirstBatch  = raceHandshakeK // первые кандидаты стартуют сразу, остальные — по отказу или по сдвигу
	refusedRetries  = 4

	raceHandshakeK   = 3               // одновременных SSH-рукопожатий в гонке (TCP/транспорт — параллельно у всех)
	raceHandshakeCap = 6 * time.Second // дедлайн одного рукопожатия под воротами
)

// hsGate — ворота SSH-рукопожатий: не больше k одновременно; освободившийся слот отдаётся ожидающему с меньшим номером
// (порядок по рангу) сразу по событию release, без таймеров.
type hsGate struct {
	mu      sync.Mutex
	k       int
	active  int
	begun   int // рукопожатий реально начато
	maxSeen int
	drops   int // из них закончились обрывом (EOF/reset/forcibly closed)
	waiters []*hsWaiter
	at      map[int]time.Time // когда путь получил слот (для замера без ожидания)
}
type hsWaiter struct {
	idx int
	ch  chan struct{}
}

func newHSGate(k int) *hsGate { return &hsGate{k: max(k, 1)} }

func (g *hsGate) grantLocked(idx int) {
	if g.at == nil {
		g.at = map[int]time.Time{}
	}
	g.at[idx] = time.Now()
	g.active++
	g.begun++
	if g.active > g.maxSeen {
		g.maxSeen = g.active
	}
}

func (g *hsGate) acquire(ctx context.Context, idx int) (func(), error) {
	g.mu.Lock()
	if g.active < g.k {
		g.grantLocked(idx)
		g.mu.Unlock()
		return g.release, nil
	}
	w := &hsWaiter{idx: idx, ch: make(chan struct{})}
	g.waiters = append(g.waiters, w)
	g.mu.Unlock()
	select {
	case <-w.ch:
		return g.release, nil
	case <-ctx.Done():
		g.mu.Lock()
		for i, x := range g.waiters {
			if x == w {
				g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
				g.mu.Unlock()
				return nil, ctx.Err()
			}
		}
		g.mu.Unlock() // слот уже выдан нам одновременно с отменой — вернуть
		g.release()
		return nil, ctx.Err()
	}
}

func (g *hsGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if len(g.waiters) == 0 {
		return
	}
	bi := 0
	for i, w := range g.waiters {
		if w.idx < g.waiters[bi].idx {
			bi = i
		}
	}
	w := g.waiters[bi]
	g.waiters = append(g.waiters[:bi], g.waiters[bi+1:]...)
	g.grantLocked(w.idx)
	close(w.ch)
}

// slotAt — момент получения слота путём idx.
func (g *hsGate) slotAt(idx int) time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.at[idx] }

func (g *hsGate) unbegin() { g.mu.Lock(); g.begun--; g.mu.Unlock() }

func (g *hsGate) noteDrop() { g.mu.Lock(); g.drops++; g.mu.Unlock() }

// busy — сервер жив, но перегружен: до SSH дошли ≥2 путей и все оборвались на рукопожатии (EOF/reset/MaxStartups).
func (g *hsGate) busy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.begun >= 2 && g.drops == g.begun
}

// isHandshakeDrop — сервер оборвал рукопожатие (перегрузка sshd/MaxStartups), а не отказал по существу.
func isHandshakeDrop(err error) bool {
	var se *sshStageError
	if !errors.As(err, &se) {
		return false
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "closed network connection") || strings.Contains(s, "host key") {
		return false
	}
	for _, m := range []string{"eof", "reset by peer", "forcibly closed", "broken pipe", "connection closed", "maxstartups"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// serverBusyError — круг гонки закончился отказами «сервер оборвал рукопожатие» при живом транспорте.
type serverBusyError struct{ err error }

func (e *serverBusyError) Error() string { return e.err.Error() }
func (e *serverBusyError) Unwrap() error { return e.err }

// raceVerify — дешёвая настоящая проверка пути после рукопожатия: глобальный запрос keepalive@openssh.com с ответом (его же шлёт
// keepalive канала). Любой ответ (и OpenSSH, и Go x/crypto отвечают, пусть «нет») доказывает, что SSH-транспорт жив в обе стороны
// до сервера, а не только баннер дошёл. Сессии/exec не используем: первая операция establish (cleanStale: pkill, затем session с
// ra-lab) повторно небезопасна — снимает серверные сессии этого ПК. Ключи сервера (repo: server/remoteagents_config.py, строки
// authorized_keys без command=/restrict; sshd только LoginGraceTime/MaxStartups/ClientAlive*) ограничений на exec не вводят, но
// запрос от них и не зависит. Заменяется в тестах.
var raceVerify = func(ctx context.Context, cl *ssh.Client) error {
	vctx, cancel := context.WithTimeout(ctx, raceVerifyTimeout)
	defer cancel()
	res := make(chan error, 1)
	go func() { _, _, err := cl.SendRequest("keepalive@openssh.com", true, nil); res <- err }()
	select {
	case err := <-res:
		return err
	case <-vctx.Done():
		return errors.New("сервер не ответил на запрос")
	}
}

var raceVerifyTimeout = 5 * time.Second

// pathRacer — sing-box, у которого есть вход на каждый путь.
type pathRacer interface {
	PathAddr(name string) string
}

func (c *chn) racer() pathRacer {
	if c.sb == nil || c.o.Mode.NoSingbox {
		return nil
	}
	r, _ := c.sb.(pathRacer)
	return r
}

// isDirectPath — путь без локального прокси чужого клиента: при чужом VPN он идёт через его TUN по маршрутам ОС.
func isDirectPath(n string) bool {
	if strings.Contains(n, "socks") || strings.HasSuffix(n, "-vpn") {
		return false
	}
	return n == "ssh-direct" || n == "vless-direct" || strings.HasPrefix(n, "ws-")
}

// raceOrder — порядок кандидатов: предпочтительный (prefer), затем хорошие перед плохими; при чужом VPN прямые пути впереди;
// внутри группы пути с известным замером по возрастанию задержки, остальные по рангу. Чистая функция.
func raceOrder(names []string, ms map[string]int, bad func(string) bool, foreign bool, prefer string) []string {
	type item struct {
		n    string
		rank int
		key  [3]int // плохой, не-прямой при чужом VPN, нет замера (порядок конфига и relay не влияют на выбор: гонка идёт на равных)
	}
	items := make([]item, len(names))
	for i, n := range names {
		it := item{n: n, rank: i}
		if bad(n) {
			it.key[0] = 1
		}
		if foreign && !isDirectPath(n) {
			it.key[1] = 1
		}
		if ms[n] <= 0 {
			it.key[2] = 1
		}
		items[i] = it
	}
	sort.SliceStable(items, func(a, b int) bool {
		x, y := items[a], items[b]
		if (x.n == prefer) != (y.n == prefer) {
			return x.n == prefer
		}
		if x.key != y.key {
			for i := range x.key {
				if x.key[i] != y.key[i] {
					return x.key[i] < y.key[i]
				}
			}
		}
		if x.key[2] == 0 && ms[x.n] != ms[y.n] {
			return ms[x.n] < ms[y.n]
		}
		return x.rank < y.rank
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.n
	}
	return out
}

func (c *chn) msSnapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.lastMs))
	for k, v := range c.lastMs {
		out[k] = v
	}
	return out
}

// markBad — путь подвёл: метка держится до события (clearBadAll/clearBadPath), по времени не забывается.
func (c *chn) markBad(n string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.powerGuard {
		return // неудача рядом со сном — сеть ещё не поднялась, путь не виноват
	}
	if c.bad == nil {
		c.bad, c.losses = map[string]bool{}, map[string]int{}
	}
	c.bad[n] = true
}

// acquire поднимает соединение до RALAB-CHANNEL-UP. Через sing-box — гонкой путей, иначе одним адресом.
// prefer — путь, который стартует первым (результат замера под живой сессией). Возвращает путь (для сообщений и состояния).
func (c *chn) acquire(ctx context.Context, first, handover bool, prefer string) (*conn, string, error) {
	path, addr := c.pickPath(ctx, first)
	if path == "" {
		return nil, "", ctx.Err()
	}
	if path == "chan" {
		if r := c.racer(); r != nil {
			if names := c.raceNames(); len(names) > 0 {
				return c.raceConnect(ctx, r, names, first, handover, prefer)
			}
		}
		if !handover && c.takeWantMeasure(first) {
			c.selectBest("")
		}
	}
	path = c.pathLabel(path)
	if handover {
		c.log.Info("handover-dial", "via", path, "addr", addr)
	} else {
		c.set("connecting", path, "", false)
		c.log.Info("dial", "via", path, "addr", addr)
	}
	k, err := c.connect(ctx, path, addr)
	if err == nil {
		c.clearBadPath(path)
	}
	return k, path, err
}

// raceNames — кандидаты гонки: закреплённый путь (ForcePath) или все пути селектора.
func (c *chn) raceNames() []string {
	names := c.sb.PathNames()
	c.mu.Lock()
	pinned, pn := c.pinned, c.pinName
	c.mu.Unlock()
	if pinned {
		for _, n := range names {
			if n == pn {
				return []string{pn}
			}
		}
	}
	return names
}

func (c *chn) raceConnect(ctx context.Context, r pathRacer, names []string, first, handover bool, prefer string) (*conn, string, error) {
	foreign := c.o.ForeignVPN != nil && c.o.ForeignVPN() != ""
	order := raceOrder(names, c.msSnapshot(), c.isBad, foreign, prefer)
	if c.isBusy() && len(order) > 2 {
		order = order[:2] // сервер перегружен: следующий круг — только лучшие 2 пути по рангу, по одному рукопожатию
	}
	c.log.Info("race-start", "msg", "гонка путей: старт "+strings.Join(order, ", ")+map[bool]string{true: " (чужой VPN: прямые первыми)", false: ""}[foreign])
	t0 := time.Now()
	atomic.AddInt32(&c.racing, 1)
	cl, ac, win, err := c.race(ctx, r, order)
	atomic.AddInt32(&c.racing, -1)
	if err != nil {
		var be *serverBusyError
		c.setBusy(errors.As(err, &be))
		c.log.Warn("race-fail", "msg", "гонка путей: ни один путь не поднял SSH за "+strconv.FormatInt(time.Since(t0).Milliseconds(), 10)+" мс", "err", err.Error())
		return nil, "", err
	}
	c.setBusy(false)
	c.log.Info("race-win", "msg", "гонка путей: "+win+" выиграл за "+strconv.FormatInt(time.Since(t0).Milliseconds(), 10)+" мс (рукопожатие+keepalive)", "via", win, "ms", time.Since(t0).Milliseconds())
	if !handover {
		c.logSwitch("", win, "гонка при подключении")
	}
	go func() { _ = c.selectPath(win) }() // селектор — для отображения «текущего пути» и прежних потребителей
	if !handover {
		c.set("connecting", win, "", false)
	}
	k, err := c.establish(ctx, win, cl, ac)
	if err != nil {
		c.markBad(win)
		return nil, win, err
	}
	c.clearBadPath(win) // успешное подключение по пути снимает метку
	if !handover && c.takeWantMeasure(first) {
		c.startMeasure(names) // замер — подсказка порядка на следующий раз: только после подъёма, по одному пути
	}
	return k, win, nil
}

type raceRes struct {
	n   string
	cl  *ssh.Client
	ac  *activityConn
	err error
	ms  int64
}

// race — гонка SSH-рукопожатий по кандидатам в порядке order; победитель возвращается открытым, остальные закрыты.
func (c *chn) race(ctx context.Context, r pathRacer, order []string) (*ssh.Client, *activityConn, string, error) {
	rctx, cancel := context.WithTimeout(ctx, c.o.DialTimeout)
	defer cancel()
	results := make(chan raceRes, len(order))
	gate := newHSGate(c.raceK())
	busyErr := func(err error) error {
		if gate.busy() {
			return &serverBusyError{err}
		}
		return err
	}
	started, inflight := 0, 0
	fails := map[string]string{}
	launch := func() {
		n := order[started]
		idx := started
		started++
		inflight++
		t := time.Now()
		go func() {
			cl, ac, err := c.dialPathG(rctx, r, n, gate, idx)
			if err == nil { // победа только по настоящей проверке: сессия и команда на сервере, а не одно рукопожатие
				if verr := raceVerify(rctx, cl); verr != nil {
					_ = cl.Close()
					cl, ac, err = nil, nil, fmt.Errorf("проверка сессии: %w", verr)
				}
			}
			results <- raceRes{n: n, cl: cl, ac: ac, err: err, ms: time.Since(t).Milliseconds()}
		}()
	}
	// проигравшие, успевшие дойти до успеха, закрываются; остальным отмена ctx обрывает рукопожатие
	drain := func() {
		left := inflight
		go func() {
			for ; left > 0; left-- {
				if x := <-results; x.err == nil {
					_ = x.cl.Close()
				}
			}
		}()
	}
	for i := 0; i < raceFirstBatch && i < len(order) && inflight < raceMaxInflight; i++ {
		launch()
	}
	// timer-ok: B разнос стартов гонки сразу после события
	timer := time.NewTimer(raceStagger)
	defer timer.Stop()
	for {
		select {
		case x := <-results:
			inflight--
			if x.err == nil {
				c.recordMs(x.n, x.ms)
				cancel() // остальные кандидаты отменены (рукопожатие победителя уже завершено и ctx его не касается)
				drain()
				return x.cl, x.ac, x.n, nil
			}
			if isHandshakeDrop(x.err) {
				gate.noteDrop()
			}
			fails[x.n] = x.err.Error()
			c.log.Warn("race-path-fail", "msg", "гонка путей: "+x.n+" отказал за "+strconv.FormatInt(x.ms, 10)+" мс", "via", x.n, "err", x.err.Error())
			if started == len(order) && inflight == 0 {
				return nil, nil, "", busyErr(raceError(order, fails))
			}
			if started < len(order) && inflight < raceMaxInflight { // предыдущий отказал — следующий стартует сразу
				launch()
				resetTimer(timer, raceStagger)
			}
		case <-timer.C:
			if started < len(order) && inflight < raceMaxInflight {
				launch()
			}
			if started < len(order) {
				timer.Reset(raceStagger)
			}
		case <-rctx.Done():
			cancel()
			drain()
			if err := ctx.Err(); err != nil {
				return nil, nil, "", err
			}
			return nil, nil, "", busyErr(raceError(order[:started], fails, "таймаут"))
		}
	}
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// raceError — одна ошибка по итогам гонки; если все отказы — несовпадение отпечатка, это видно по тексту (isHostKeyMismatch).
func raceError(tried []string, fails map[string]string, extra ...string) error {
	all, firstMismatch := len(fails) > 0, ""
	var parts []string
	for _, n := range tried {
		f, ok := fails[n]
		if !ok {
			parts = append(parts, n+": не успел")
			all = false
			continue
		}
		if !strings.Contains(f, "host key mismatch") {
			all = false
		} else if firstMismatch == "" {
			firstMismatch = f
		}
		if len(f) > 120 {
			f = f[:120] + "…"
		}
		parts = append(parts, n+": "+f)
	}
	if all {
		return errors.New(firstMismatch)
	}
	msg := "гонка путей: ни один путь не прошёл (" + strings.Join(parts, "; ") + ")"
	if len(extra) > 0 {
		msg += " — " + extra[0]
	}
	if len(msg) > 400 {
		msg = msg[:400] + "…"
	}
	return errors.New(msg)
}

// dialPath — SSH-рукопожатие по входу пути. Отказ TCP на входе sing-box (перезапуск, порт ещё не слушает) — не отказ пути:
// ждём событие Ready (или короткий шаг, если Ready уже закрыт) и берём адрес заново — порты могли смениться.
func (c *chn) dialPath(ctx context.Context, r pathRacer, name string) (*ssh.Client, *activityConn, error) {
	return c.dialPathG(ctx, r, name, nil, 0)
}

func (c *chn) dialPathG(ctx context.Context, r pathRacer, name string, g *hsGate, idx int) (*ssh.Client, *activityConn, error) {
	if err := c.faultErr(name); err != nil {
		return nil, nil, err
	}
	var lastErr error
	ready0 := c.sb.Ready()
	for attempt := 0; ; attempt++ {
		addr := r.PathAddr(name)
		if addr == "" {
			return nil, nil, fmt.Errorf("у пути %s нет входа sing-box", name)
		}
		cl, ac, err := c.dialG(ctx, addr, g, idx)
		if err == nil {
			return cl, ac, nil
		}
		lastErr = err
		var te *tcpError
		if !errors.As(err, &te) || c.isBusy() || attempt >= refusedRetries || ctx.Err() != nil { // сервер busy — одна попытка
			return nil, nil, lastErr
		}
		// Событие, не таймер: Ready закрыт и канал тот же, что до попытки, — отказ настоящий (путь не удался);
		// иначе sing-box перезапускается — ждём событие нового Ready.
		rd := c.sb.Ready()
		select {
		case <-rd:
			if rd == ready0 {
				return nil, nil, lastErr
			}
		default:
			select {
			case <-rd:
			case <-ctx.Done():
				return nil, nil, lastErr
			}
		}
		ready0 = rd
	}
}

// measureBG — замер путей в фоне: журнал и подсказка порядка гонки. Выбор пути не меняет.
func (c *chn) measureBG(names []string) {
	ms := c.measurePaths(names)
	var parts []string
	for _, n := range names {
		if v, ok := ms[n]; ok && v > 0 {
			parts = append(parts, n+"="+strconv.Itoa(v))
		} else {
			parts = append(parts, n+"=fail")
		}
	}
	c.mu.Lock()
	c.lastMs = ms
	c.mu.Unlock()
	c.log.Info("path-measure", "msg", "замер путей (фон): "+strings.Join(parts, " "))
}

// recordMs — метрика пути по реальной работе канала: время рукопожатия + ответа сервера на keepalive (мс, минимум 1).
func (c *chn) recordMs(n string, ms int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastMs == nil {
		c.lastMs = map[string]int{}
	}
	c.lastMs[n] = max(int(ms), 1)
}

// noteLiveRTT — RTT keepalive живой сессии: обновляет метрику текущего пути (событие ответа, не опрос).
func (c *chn) noteLiveRTT(d time.Duration) {
	c.mu.Lock()
	p, up := c.st.Path, c.st.State == "up"
	c.mu.Unlock()
	if up && p != "" {
		c.recordMs(p, d.Milliseconds())
	}
}

// logSwitch — строка журнала о смене пути: откуда, куда, причина, метрики.
func (c *chn) logSwitch(from, to, why string) {
	ms := c.msSnapshot()
	c.log.Info("path-switch", "from", from, "to", to, "why", why, "from_ms", ms[from], "to_ms", ms[to],
		"msg", "путь: "+from+" -> "+to+" ("+why+"), ms: "+strconv.Itoa(ms[from])+" -> "+strconv.Itoa(ms[to]))
}

// raceK — сколько SSH-рукопожатий одновременно: при перегрузке сервера — по одному.
func (c *chn) raceK() int {
	if c.isBusy() {
		return 1
	}
	return raceHandshakeK
}

func (c *chn) isBusy() bool   { c.mu.Lock(); defer c.mu.Unlock(); return c.busy }
func (c *chn) setBusy(b bool) { c.mu.Lock(); c.busy = b; c.mu.Unlock() }
