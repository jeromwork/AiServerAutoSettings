//go:build windows || linux || (darwin && cgo)

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"fyne.io/systray"

	"remoteagents/internal/api"
	"remoteagents/internal/config"
	"remoteagents/internal/core"
	"remoteagents/internal/platform"
	"remoteagents/internal/supervise"
)

// tray — значок в области уведомлений сторожа. Состояние берёт из потока событий страницы (SSE /api/events):
// без опросов; обрыв потока = ядро перезапускается, новое соединение — по сообщению ядра «ui» (trayURL).
type tray struct {
	p      api.Paths
	cancel func() // выход, когда ядро недоступно

	mu      sync.Mutex
	pageURL string
	stream  context.CancelFunc
	paused  bool
	state   string
	path    string

	pause       *systray.MenuItem
	diskItem    *systray.MenuItem
	happierItem *systray.MenuItem
	pageItem    *systray.MenuItem
	vpnItem     *systray.MenuItem
	alerts      []core.Alert // активные тревоги (событие alerts)
	disk        string       // последнее состояние Диска
	vpnMode     string       // режим VPN из ядра (off|auto|only); "" — неизвестен
	connected   bool         // поток событий ядра подключён
	lw          *api.LocalWeb
	cfgErr      string // почему конфиг не читается ("" — читается или его нет)
	notif       alertNotifier
}

var theTray *tray

// startTray запускает значок в отдельной горутине; возвращает функцию снятия значка.
func startTray(ctx context.Context, home string, cancel func()) func() {
	t := &tray{p: api.NewPaths(home), cancel: cancel, state: ""}
	theTray = t
	done := make(chan struct{})
	go func() {
		defer close(done)
		systray.Run(t.onReady, func() {})
	}()
	return func() {
		systray.Quit()
		select {
		case <-done:
		case <-time.After(2 * time.Second): // timer-ok: A дедлайн выхода трея
		}
	}
}

// trayURL — ядро сообщило адрес страницы: (пере)подключить поток событий.
func trayURL(u string) {
	if t := theTray; t != nil {
		t.setURL(u)
	}
}

func (t *tray) onReady() {
	systray.SetIcon(icon(colGray, false))
	systray.SetTitle("RemoteAgents")
	systray.SetTooltip("RemoteAgents — запускается")
	t.happierItem = systray.AddMenuItem("Открыть Happier", "")
	t.pageItem = systray.AddMenuItem("Состояние и настройки", "")
	t.diskItem = systray.AddMenuItem("Папка Диска", "")
	systray.AddSeparator()
	t.vpnItem = systray.AddMenuItemCheckbox("VPN", "", false)
	t.pause = systray.AddMenuItem("Пауза", "")
	systray.AddSeparator()
	quit := systray.AddMenuItem("Выход", "")
	systray.SetOnTapped(t.click)
	t.update(func() {})
	go func() {
		for {
			select {
			case <-t.happierItem.ClickedCh:
				t.click()
			case <-t.pageItem.ClickedCh:
				t.open()
			case <-t.pause.ClickedCh:
				t.togglePause()
			case <-t.diskItem.ClickedCh:
				go func() { _ = t.call("/api/disk/open", url.Values{}) }()
			case <-t.vpnItem.ClickedCh:
				go t.toggleVPN()
			case <-quit.ClickedCh:
				t.exit()
				return
			}
		}
	}()
}

// click — клик по значку: Happier (адрес из конфига), а если его нет — страница состояния.
func (t *tray) click() {
	t.mu.Lock()
	lw := t.lw
	t.mu.Unlock()
	if h, target := clickTarget(lw, t.currentURL()); h {
		go t.openHappier(false)
	} else if target != "" {
		_ = openURL(target)
	}
}

// openHappier спрашивает адрес у ядра (оно проверяет, что Happier отвечает; нет — тревога) и открывает его в браузере.
// once — автооткрытие после применения конфига: ядро отдаёт адрес один раз. Адрес с ключом никуда не пишется.
func (t *tray) openHappier(once bool) {
	path := "/api/happier"
	if once {
		path += "?once=1"
	}
	var r struct {
		OK  bool
		URL string
	}
	if t.getJSON(path, &r) != nil || !r.OK || r.URL == "" {
		return // причина — в тревоге «Happier на сервере не отвечает» (событие alerts) или страница покажет её сама
	}
	_ = openURL(r.URL)
}

// getJSON — GET к API страницы с токеном из адреса; ответ разбирается в v.
func (t *tray) getJSON(path string, v any) error {
	u, err := url.Parse(t.currentURL())
	if err != nil || u.Host == "" {
		return os.ErrNotExist
	}
	req, err := http.NewRequest(http.MethodGet, u.Scheme+"://"+u.Host+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Token", u.Query().Get("t"))
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

// loadHappier читает happier.localWeb из текущего конфига (один раз на подключение к ядру).
func (t *tray) loadHappier() {
	cfg, _, err := config.Load(t.p, nil)
	var lw *api.LocalWeb
	if err == nil && cfg != nil {
		lw = cfg.Happier.LocalWeb
	}
	msg := configProblem(err)
	t.update(func() { t.lw, t.cfgErr = lw, msg })
}

// toggleVPN — галочка «VPN»: включён → выключить (всегда срабатывает), выключен → режим auto.
func (t *tray) toggleVPN() {
	t.mu.Lock()
	on := t.vpnMode != "" && t.vpnMode != "off"
	t.mu.Unlock()
	if on {
		t.vpnOff()
		return
	}
	_ = t.call("/api/vpn", url.Values{"mode": {"auto"}})
}

// currentURL — адрес из state\webui.url (свежий), иначе последний из сообщения ядра.
func (t *tray) currentURL() string {
	if b, err := os.ReadFile(filepath.Join(t.p.State, core.UIURLFile)); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pageURL
}

func (t *tray) open() {
	if u := t.currentURL(); u != "" {
		_ = openURL(u)
	}
}

// call — POST к API страницы с токеном из адреса.
func (t *tray) call(path string, form url.Values) error {
	raw := t.currentURL()
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return os.ErrNotExist
	}
	req, err := http.NewRequest(http.MethodPost, u.Scheme+"://"+u.Host+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("X-Token", u.Query().Get("t"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cl := &http.Client{Timeout: 60 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (t *tray) togglePause() {
	t.mu.Lock()
	on := !t.paused
	t.mu.Unlock()
	v := "0"
	if on {
		v = "1"
	}
	go func() { _ = t.call("/api/pause", url.Values{"on": {v}}) }() // итог придёт событием "pause"
}

// vpnOff — «Выключить VPN» всегда срабатывает: сначала быстрый запрос к ядру (3 с), нет ответа/ошибка (ядро зависло, страница недоступна) —
// сторож сам убивает ядро (оно уносит с собой sing-box), cleanup снимает адаптер и фильтры, новое ядро стартует с выключенным VPN.
func (t *tray) vpnOff() {
	if t.callQuick("/api/vpn/off", 3*time.Second) == nil {
		go func() { _ = t.call("/api/vpn", url.Values{"mode": {"off"}}) }() // и в конфиг, чтобы после перезапуска не включился
		return
	}
	_ = supervise.ForceVPNOff(t.p)
}

// callQuick — POST к API страницы с коротким тайм-аутом; ошибка и не-200 — неудача.
func (t *tray) callQuick(path string, d time.Duration) error {
	raw := t.currentURL()
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return os.ErrNotExist
	}
	req, err := http.NewRequest(http.MethodPost, u.Scheme+"://"+u.Host+path, strings.NewReader(""))
	if err != nil {
		return err
	}
	req.Header.Set("X-Token", u.Query().Get("t"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: d}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var r struct{ OK bool }
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&r) != nil || !r.OK {
		return os.ErrInvalid
	}
	return nil
}

func (t *tray) exit() {
	if err := t.call("/api/exit", url.Values{}); err != nil {
		t.cancel() // ядра нет: останавливаем сторожа сами
	}
}

func (t *tray) setURL(u string) {
	t.mu.Lock()
	if t.stream != nil {
		t.stream()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.stream, t.pageURL = cancel, u
	t.mu.Unlock()
	go t.follow(ctx, u)
}

// follow читает SSE страницы до обрыва.
func (t *tray) follow(ctx context.Context, raw string) {
	u, err := url.Parse(raw)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.Scheme+"://"+u.Host+"/api/events", nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Token", u.Query().Get("t"))
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.update(func() { t.state, t.connected = "", false })
		return
	}
	defer resp.Body.Close()
	t.update(func() { t.connected = true; t.notif.reset() })
	go t.loadHappier()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var kind string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			kind = line[7:]
		case strings.HasPrefix(line, "data: "):
			t.event(kind, []byte(line[6:]))
		}
	}
	if ctx.Err() == nil {
		t.update(func() { t.state, t.connected = "", false }) // ядро ушло; новый адрес придёт, когда сторож поднимет ядро
	}
}

func (t *tray) event(kind string, data []byte) {
	switch kind {
	case "channel":
		var m struct{ State, Path string }
		if json.Unmarshal(data, &m) == nil {
			t.update(func() { t.state, t.path = strings.ToLower(m.State), m.Path })
			if strings.EqualFold(m.State, "up") {
				go t.openHappier(true) // после применения конфига — один раз открыть Happier (ядро решает, нужно ли)
			}
		}
	case "config":
		go t.loadHappier() // конфиг применён: «Открыть Happier» и «Диск» без перезапуска значка
	case "disk":
		var m struct{ State, Text, Why string }
		if json.Unmarshal(data, &m) == nil {
			t.diskEvent(m.State, m.Text, m.Why)
		}
	case "alerts":
		var m struct{ Alerts []core.Alert }
		if json.Unmarshal(data, &m) == nil {
			var fresh []core.Alert
			t.update(func() { t.alerts = m.Alerts; fresh = t.notif.fresh(m.Alerts) })
			// На Linux/macOS уведомление показывает ядро (по тому же переходу); в Windows — значок, по одному на тревогу.
			if runtime.GOOS == "windows" {
				for _, a := range fresh {
					go balloon("RemoteAgents — ошибка", a.Text)
				}
			}
		}
	case "vpn":
		var m struct{ Mode string }
		if json.Unmarshal(data, &m) == nil {
			t.update(func() { t.vpnMode = m.Mode })
		}
	case "status":
		var m struct {
			Paused bool
			VPN    struct{ Mode string }
			Disk   struct{ State string }
		}
		if json.Unmarshal(data, &m) == nil {
			t.update(func() { t.paused, t.vpnMode, t.disk = m.Paused, m.VPN.Mode, m.Disk.State })
		}
	case "pause":
		var m struct {
			Action, Stage string
			Paused        bool
		}
		if json.Unmarshal(data, &m) == nil && (m.Stage == "done" || m.Stage == "error") {
			t.update(func() { t.paused = m.Paused })
		}
	}
}

func (t *tray) update(f func()) {
	t.mu.Lock()
	f()
	paused, state, path, alerts := t.paused, t.state, t.path, t.alerts
	v := buildMenuView(t.connected, happierConfigured(t.lw), t.disk, t.vpnMode, t.cfgErr)
	t.mu.Unlock()
	if t.pause == nil || t.vpnItem == nil {
		return
	}
	tip, name := core.TrayStatus(state, path, paused, alerts)
	if paused {
		t.pause.SetTitle("Продолжить")
	} else {
		t.pause.SetTitle("Пауза")
	}
	systray.SetTooltip(tip)
	systray.SetIcon(icon(trayColor(name), len(alerts) > 0))
	setItem(t.happierItem, v.Happier)
	setItem(t.pageItem, v.Page)
	setItem(t.diskItem, v.Disk)
	setItem(t.pause, v.Pause)
	setItem(t.vpnItem, v.VPN)
	if v.VPNOn {
		t.vpnItem.SetTitle("VPN: включён")
		t.vpnItem.Check()
	} else {
		t.vpnItem.SetTitle("VPN: выключен")
		t.vpnItem.Uncheck()
	}
}

// setItem — доступность пункта и подсказка (у серого пункта — причина).
func setItem(m *systray.MenuItem, v menuItemView) {
	if m == nil {
		return
	}
	m.SetTooltip(v.Tip)
	if v.Enabled {
		m.Enable()
	} else {
		m.Disable()
	}
}

// diskEvent запоминает состояние Диска (пункт «Папка Диска» доступен, когда Диск настроен).
func (t *tray) diskEvent(state, _, _ string) { t.update(func() { t.disk = state }) }

// balloon — всплывающее сообщение у значка (общая реализация в platform.Notify).
func balloon(title, text string) { platform.Notify(title, text) }
