package core

import (
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"remoteagents/internal/platform"
)

// Единая модель тревог: набор активных критичных/предупреждающих состояний. Тревоги входят и выходят только по событиям
// (канал, sing-box, VPN, Диск, обновление); на каждое изменение — событие "alerts" (страница, трей) и одно оповещение ОС.

const (
	AlertCrit = "crit"
	AlertWarn = "warn"
)

// ID тревог.
const (
	AlertServerDown     = "server-down"       // канал не поднимается: круг по всем путям закончился неудачей
	AlertServerBusy     = "server-busy"       // сервер перегружен (источник — E5)
	AlertPortBusy       = "port-busy"         // sing-box не получил локальный порт
	AlertVPNDown        = "vpn-down"          // VPN не работает, интернет идёт напрямую
	AlertVPNBlocked     = "vpn-blocked"       // VPN не работает, интернет перекрыт («только наш адрес»)
	AlertExit104Dead    = "exit104-dead"      // сервер доступен, выход 104 не работает
	AlertDiskError      = "disk-error"        // Диск в состоянии error
	AlertUpdateFailed   = "update-failed"     // обновление не выполнено
	AlertUpdateRollback = "update-rolledback" // новая версия не заработала, возвращена прежняя
	AlertLanError       = "lan-error"         // TUN ЛВС не поднялся
	AlertHappierDown    = "happier-down"      // Happier на сервере не отвечает (проверка перед открытием)
	AlertGeoIPMissing   = "geoip-missing"     // VPN auto: нет списка адресов РФ
	// AlertFault (fault.go) — включена имитация отказа
)

// Alert — активная тревога.
type Alert struct {
	ID    string    `json:"id"`
	Level string    `json:"level"`
	Text  string    `json:"text"`
	Since time.Time `json:"since"`
}

// Toast — одно оповещение ОС.
type Toast struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// AlertSink — точка расширения: получатель переходов тревог (например, отправка в Telegram). Вызывается синхронно, не блокировать.
type AlertSink interface {
	AlertRaised(Alert)  // тревога появилась или изменила уровень/текст
	AlertCleared(Alert) // тревога снята
}

// AlertSet — набор активных тревог.
type AlertSet struct {
	mu    sync.Mutex
	m     map[string]Alert
	sinks []AlertSink
	now   func() time.Time
}

func NewAlertSet() *AlertSet { return &AlertSet{m: map[string]Alert{}, now: time.Now} }

func (s *AlertSet) AddSink(k AlertSink) {
	s.mu.Lock()
	s.sinks = append(s.sinks, k)
	s.mu.Unlock()
}

// Set — поднять/обновить тревогу. changed=false при повторе того же состояния (без дубля оповещения).
func (s *AlertSet) Set(id, level, text string) (changed bool, t *Toast) {
	s.mu.Lock()
	old, ok := s.m[id]
	if ok && old.Level == level && old.Text == text {
		s.mu.Unlock()
		return false, nil
	}
	a := Alert{ID: id, Level: level, Text: text, Since: s.now()}
	if ok {
		a.Since = old.Since
	}
	s.m[id] = a
	sinks := append([]AlertSink(nil), s.sinks...)
	s.mu.Unlock()
	for _, k := range sinks {
		k.AlertRaised(a)
	}
	return true, &Toast{Title: "RemoteAgents", Text: text}
}

// Clear — снять тревогу. Оповещение «восстановлено» — только если снималась crit.
func (s *AlertSet) Clear(id string) (changed bool, t *Toast) {
	s.mu.Lock()
	old, ok := s.m[id]
	if !ok {
		s.mu.Unlock()
		return false, nil
	}
	delete(s.m, id)
	sinks := append([]AlertSink(nil), s.sinks...)
	s.mu.Unlock()
	for _, k := range sinks {
		k.AlertCleared(old)
	}
	if old.Level == AlertCrit {
		return true, &Toast{Title: "RemoteAgents", Text: "Восстановлено: " + old.Text}
	}
	return true, nil
}

// List — активные тревоги: сначала crit, внутри уровня по времени появления.
func (s *AlertSet) List() []Alert {
	s.mu.Lock()
	out := make([]Alert, 0, len(s.m))
	for _, a := range s.m {
		out = append(out, a)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Level != out[j].Level {
			return out[i].Level == AlertCrit
		}
		if !out[i].Since.Equal(out[j].Since) {
			return out[i].Since.Before(out[j].Since)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// TrayStatus — чистая функция выбора цвета и подсказки значка: худшее из (канал, тревоги). color: gray|green|yellow|red.
// crit → red, warn → yellow; подсказка при тревогах — текст самой тяжёлой.
func TrayStatus(state, path string, paused bool, alerts []Alert) (tip, color string) {
	rank := map[string]int{"gray": 0, "green": 1, "yellow": 2, "red": 3}
	switch {
	case paused:
		tip, color = "RemoteAgents — пауза", "gray"
	case state == "up":
		tip, color = "RemoteAgents — связь есть", "green"
		if path != "" {
			tip = "RemoteAgents — связь через " + path
		}
	case state == "down" || state == "error":
		tip, color = "RemoteAgents — нет связи", "red"
	case state == "":
		tip, color = "RemoteAgents — ожидание ядра", "gray"
	default:
		tip, color = "RemoteAgents — идёт подключение", "yellow"
	}
	var top *Alert
	for i := range alerts {
		a := &alerts[i]
		ac := "yellow"
		if a.Level == AlertCrit {
			ac = "red"
		}
		if rank[ac] > rank[color] {
			color = ac
		}
		if top == nil || (a.Level == AlertCrit && top.Level != AlertCrit) {
			top = a
		}
	}
	if top != nil {
		tip = "RemoteAgents — " + top.Text
	}
	return tip, color
}

// alertsApply — применить набор изменений и опубликовать событие "alerts" (с оповещениями ОС вне Windows: там их показывает трей).
func (c *core) alertsPublish(toasts []*Toast) {
	var ts []Toast
	for _, t := range toasts {
		if t != nil {
			ts = append(ts, *t)
		}
	}
	if len(ts) == 0 && !c.alertsDirty.Swap(false) {
		return
	}
	c.publishRaw("alerts", map[string]any{"alerts": c.alerts.List(), "toasts": ts})
	if runtime.GOOS != "windows" {
		for _, t := range ts {
			platform.Notify(t.Title, t.Text)
		}
	}
}

func (c *core) alertSet(id, level, text string) {
	if c.alerts == nil {
		return
	}
	ch, t := c.alerts.Set(id, level, text)
	if ch {
		c.alertsDirty.Store(true)
	}
	c.alertsPublish([]*Toast{t})
}

func (c *core) alertClear(id string) {
	if c.alerts == nil {
		return
	}
	ch, t := c.alerts.Clear(id)
	if ch {
		c.alertsDirty.Store(true)
	}
	c.alertsPublish([]*Toast{t})
}

func (c *core) alertPort(msg string) {
	c.portMu.Lock()
	c.sbPortBusy = msg != ""
	c.portMu.Unlock()
	c.alertPortRefresh()
}

// alertFwdPorts — итог привязки фиксированных портов проброса на ПК (Happier и др.): busy — занятые порты.
func (c *core) alertFwdPorts(busy string) {
	c.portMu.Lock()
	c.fwPortsBusy = busy
	c.portMu.Unlock()
	c.alertPortRefresh()
}

// alertPortRefresh — единая тревога port-busy из двух источников (порт sing-box, порты проброса).
func (c *core) alertPortRefresh() {
	c.portMu.Lock()
	sb, fw := c.sbPortBusy, c.fwPortsBusy
	c.portMu.Unlock()
	switch {
	case sb:
		c.alertSet(AlertPortBusy, AlertCrit, "Нет свободного локального порта для канала: освободите порт или перезапустите программу")
	case fw != "":
		c.alertSet(AlertPortBusy, AlertWarn, "Порт проброса занят другой программой ("+fw+"): освободите его, привязка повторится сама")
	default:
		c.alertClear(AlertPortBusy)
	}
}

// alertsObserve — источники тревог по событиям core.publish (без опросов).
func (c *core) alertsObserve(kind string, data any) {
	if c.alerts == nil {
		return
	}
	switch kind {
	case "channel":
		m, _ := data.(map[string]any)
		st, _ := m["state"].(string)
		switch {
		case st == "up":
			c.alertClear(AlertServerDown)
			c.alertClear(AlertServerBusy)
		case st == "down" && m["roundEnd"] == true && m["busy"] == true:
			c.alertClear(AlertServerDown) // сервер жив, но перегружен — не «недоступен»
			c.alertSet(AlertServerBusy, AlertWarn, "Сервер перегружен, подключение отложено")
		case st == "down" && m["roundEnd"] == true:
			c.alertClear(AlertServerBusy)
			c.alertSet(AlertServerDown, AlertCrit, "Сервер недоступен: ни один путь не подключился")
		}
	case "vpn":
		m, _ := data.(map[string]any)
		b, _ := m["banner"].(map[string]any)
		k, _ := b["kind"].(string)
		want := map[string]string{} // id -> level
		switch k {
		case BannerBlocked:
			want[AlertVPNBlocked] = AlertCrit
		case BannerDirect:
			want[AlertVPNDown] = AlertWarn
		case BannerExitDeadBlocked:
			want[AlertExit104Dead] = AlertCrit
		case BannerExitDeadDirect:
			want[AlertExit104Dead] = AlertWarn
		}
		if _, ok := want[AlertExit104Dead]; !ok && m["cause"] == "exit104" {
			want[AlertExit104Dead] = AlertWarn // проверка выхода: 104 мёртв — при любом состоянии VPN, не только failopen/blocked
			if lk, _ := m["lock"].(bool); lk {
				want[AlertExit104Dead] = AlertCrit
			}
		}
		for _, id := range []string{AlertVPNBlocked, AlertVPNDown, AlertExit104Dead} {
			if lv, ok := want[id]; ok {
				txt := VPNBannerText(k)
				if id == AlertExit104Dead && (k != BannerExitDeadBlocked && k != BannerExitDeadDirect) {
					txt = VPNBannerText(BannerExitDeadDirect)
					if lv == AlertCrit {
						txt = VPNBannerText(BannerExitDeadBlocked)
					}
				}
				c.alertSet(id, lv, txt)
			} else {
				c.alertClear(id)
			}
		}
		lan, _ := m["lan"].(map[string]any)
		if ls, _ := lan["state"].(string); ls == "error" {
			why, _ := lan["reason"].(string)
			if why == "" {
				why = "TUN ЛВС не поднялся"
			}
			c.alertSet(AlertLanError, AlertWarn, "ЛВС: "+sanitize(why))
		} else {
			c.alertClear(AlertLanError)
		}
	case "disk":
		m, _ := data.(map[string]any)
		st, _ := m["state"].(string)
		text, _ := m["text"].(string)
		why, _ := m["why"].(string)
		switch st {
		case "error":
			t := "Диск: " + text
			if why != "" {
				t += " — " + why
			}
			c.alertSet(AlertDiskError, AlertWarn, t)
		case "":
		default:
			c.alertClear(AlertDiskError)
		}
	case "update":
		m, _ := data.(map[string]any)
		st, _ := m["stage"].(string)
		text, _ := m["text"].(string)
		switch st {
		case "error":
			c.alertSet(AlertUpdateFailed, AlertCrit, updateFailText(text))
		case "rolledback":
			c.alertSet(AlertUpdateRollback, AlertWarn, text)
		case "ready", "uptodate", "checking", "downloading", "verifying", "restarting":
			c.alertClear(AlertUpdateFailed)
			if st == "ready" || st == "uptodate" {
				c.alertClear(AlertUpdateRollback)
			}
		}
	}
}

// updateFailText — текст тревоги «обновление не удалось»: причина и что делать.
func updateFailText(reason string) string {
	reason = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(reason), "Обновление не выполнено:"))
	reason = strings.TrimRight(reason, ". ")
	low := strings.ToLower(reason)
	hint := "повторите позже кнопкой «Обновить» на странице; если не помогает — сообщите администратору"
	switch {
	case strings.Contains(low, "dns") || strings.Contains(low, "нет ответа") || strings.Contains(low, "соединение") || strings.Contains(low, "timeout"):
		hint = "проверьте интернет и VPN, затем нажмите «Обновить» на странице"
	case strings.Contains(low, "подпис") || strings.Contains(low, "контрольн"):
		hint = "не запускайте этот файл, сообщите администратору"
	}
	return "Не удалось обновить: " + reason + ". Что сделать: " + hint + "."
}
