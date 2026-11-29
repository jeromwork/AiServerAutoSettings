package core

import (
	"strings"
	"testing"
)

type sinkRec struct{ raised, cleared []string }

func (s *sinkRec) AlertRaised(a Alert)  { s.raised = append(s.raised, a.ID) }
func (s *sinkRec) AlertCleared(a Alert) { s.cleared = append(s.cleared, a.ID) }

func TestAlertSetEnterExitDedupe(t *testing.T) {
	s := NewAlertSet()
	k := &sinkRec{}
	s.AddSink(k)
	if ch, tt := s.Set(AlertServerDown, AlertCrit, "нет связи"); !ch || tt == nil {
		t.Fatal("вход тревоги: нужно изменение и тост")
	}
	if ch, tt := s.Set(AlertServerDown, AlertCrit, "нет связи"); ch || tt != nil {
		t.Fatal("повтор того же состояния не должен давать тост")
	}
	if ch, tt := s.Set(AlertServerDown, AlertWarn, "нет связи"); !ch || tt == nil {
		t.Fatal("смена уровня — новое оповещение")
	}
	s.Set(AlertServerDown, AlertCrit, "нет связи")
	ch, tt := s.Clear(AlertServerDown)
	if !ch || tt == nil || tt.Text != "Восстановлено: нет связи" {
		t.Fatalf("снятие crit: тост «восстановлено», получили %+v", tt)
	}
	if ch, tt := s.Clear(AlertServerDown); ch || tt != nil {
		t.Fatal("повторное снятие молчит")
	}
	s.Set(AlertDiskError, AlertWarn, "диск")
	if ch, tt := s.Clear(AlertDiskError); !ch || tt != nil {
		t.Fatal("снятие warn: изменение есть, тоста нет")
	}
	if len(k.raised) != 4 || len(k.cleared) != 2 {
		t.Fatalf("sink: %v %v", k.raised, k.cleared)
	}
}

func TestAlertSetOrderCritFirst(t *testing.T) {
	s := NewAlertSet()
	s.Set(AlertDiskError, AlertWarn, "d")
	s.Set(AlertServerDown, AlertCrit, "s")
	l := s.List()
	if len(l) != 2 || l[0].ID != AlertServerDown {
		t.Fatalf("crit должен быть первым: %+v", l)
	}
}

func TestTrayStatus(t *testing.T) {
	warn := []Alert{{ID: "a", Level: AlertWarn, Text: "предупреждение"}}
	crit := []Alert{{ID: "a", Level: AlertWarn, Text: "w"}, {ID: "b", Level: AlertCrit, Text: "авария"}}
	cases := []struct {
		state  string
		paused bool
		al     []Alert
		color  string
		tip    string
	}{
		{"up", false, nil, "green", "RemoteAgents — связь через p"},
		{"up", false, warn, "yellow", "RemoteAgents — предупреждение"},
		{"up", false, crit, "red", "RemoteAgents — авария"},
		{"down", false, warn, "red", "RemoteAgents — предупреждение"},
		{"connecting", false, nil, "yellow", "RemoteAgents — идёт подключение"},
		{"", false, nil, "gray", "RemoteAgents — ожидание ядра"},
		{"up", true, nil, "gray", "RemoteAgents — пауза"},
	}
	for i, c := range cases {
		tip, col := TrayStatus(c.state, "p", c.paused, c.al)
		if col != c.color || tip != c.tip {
			t.Errorf("%d: %s %q, ждали %s %q", i, col, tip, c.color, c.tip)
		}
	}
}

func TestAlertsObserveSources(t *testing.T) {
	c := &core{alerts: NewAlertSet()}
	c.alertsObserve("channel", map[string]any{"state": "down", "roundEnd": false})
	if len(c.alerts.List()) != 0 {
		t.Fatal("промежуточный down — не тревога")
	}
	c.alertsObserve("channel", map[string]any{"state": "down", "roundEnd": true})
	c.alertsObserve("vpn", map[string]any{"banner": map[string]any{"kind": BannerExitDeadBlocked}, "lan": map[string]any{"state": "error", "reason": "x"}})
	if len(c.alerts.List()) != 3 {
		t.Fatalf("server-down, exit104-dead, lan-error: %+v", c.alerts.List())
	}
	c.alertsObserve("vpn", map[string]any{"banner": map[string]any{"kind": ""}, "lan": map[string]any{"state": "ok"}})
	c.alertsObserve("channel", map[string]any{"state": "up"})
	c.alertPort("busy")
	c.alertsObserve("update", map[string]any{"stage": "rolledback", "text": "откат"})
	c.alertsObserve("update", map[string]any{"stage": "error", "text": "сбой"})
	if len(c.alerts.List()) != 3 {
		t.Fatalf("port-busy, update-rolledback, update-failed: %+v", c.alerts.List())
	}
	c.alertPort("")
	c.alertsObserve("update", map[string]any{"stage": "ready"})
	if len(c.alerts.List()) != 0 {
		t.Fatalf("всё снято: %+v", c.alerts.List())
	}
}

func TestAlertServerBusySetClear(t *testing.T) {
	c := &core{alerts: NewAlertSet()}
	c.alertsObserve("channel", map[string]any{"state": "down", "roundEnd": true, "busy": true})
	l := c.alerts.List()
	if len(l) != 1 || l[0].ID != AlertServerBusy || l[0].Level != AlertWarn || l[0].Text != "Сервер перегружен, подключение отложено" {
		t.Fatalf("ждали одну server-busy warn: %+v", l)
	}
	c.alertsObserve("channel", map[string]any{"state": "down", "roundEnd": true}) // дошло до server-down: busy снята
	l = c.alerts.List()
	if len(l) != 1 || l[0].ID != AlertServerDown {
		t.Fatalf("ждали только server-down: %+v", l)
	}
	c.alertsObserve("channel", map[string]any{"state": "down", "roundEnd": true, "busy": true})
	if l = c.alerts.List(); len(l) != 1 || l[0].ID != AlertServerBusy {
		t.Fatalf("busy вместо down: %+v", l)
	}
	c.alertsObserve("channel", map[string]any{"state": "up"})
	if len(c.alerts.List()) != 0 {
		t.Fatalf("up снимает: %+v", c.alerts.List())
	}
}

func TestAlertExit104DeadAnyState(t *testing.T) {
	c := &core{alerts: NewAlertSet()}
	c.alertsObserve("vpn", map[string]any{"state": "up", "cause": "exit104", "banner": nil})
	l := c.alerts.List()
	if len(l) != 1 || l[0].ID != AlertExit104Dead || l[0].Level != AlertWarn {
		t.Fatalf("up+exit104: %+v", l)
	}
	c.alertsObserve("vpn", map[string]any{"state": "up", "cause": "exit104", "lock": true})
	if l = c.alerts.List(); len(l) != 1 || l[0].Level != AlertCrit {
		t.Fatalf("lock: %+v", l)
	}
	c.alertsObserve("vpn", map[string]any{"state": "up"}) // проверка выхода успешна — cause снят
	if len(c.alerts.List()) != 0 {
		t.Fatalf("не снята: %+v", c.alerts.List())
	}
}

func TestAlertPortBusyTwoSources(t *testing.T) {
	c := &core{alerts: NewAlertSet()}
	c.alertFwdPorts("47831")
	if l := c.alerts.List(); len(l) != 1 || l[0].ID != AlertPortBusy || l[0].Level != AlertWarn {
		t.Fatalf("fw: %+v", l)
	}
	c.alertPort("x") // sing-box тоже — crit
	c.alertFwdPorts("")
	if l := c.alerts.List(); len(l) != 1 || l[0].Level != AlertCrit {
		t.Fatalf("sb держит: %+v", l)
	}
	c.alertPort("")
	if len(c.alerts.List()) != 0 {
		t.Fatal("не снята")
	}
}

func TestBuildOf(t *testing.T) {
	for v, want := range map[string]int{"3.0.43-test": 43, "3.0.33": 33, "dev": 0, "3.0.7-g12ab": 7, "": 0} {
		if got := buildOf(v); got != want {
			t.Errorf("%q: %d, ждали %d", v, got, want)
		}
	}
	c := &core{f: Flags{Version: "3.0.43-test"}}
	if !c.isDevBuild() {
		t.Fatal("-test — dev: автообновление выключено")
	}
}

// Отказ «выход 104 мёртв» снят: событие перепроверки запускается только при установленном exitDead; без него — ничего.
func TestRecheckExitDeadOnlyWhenDead(t *testing.T) {
	var g *tunGuard
	g.recheckExitDead(nil, "x") // nil-защита
	g = &tunGuard{}
	g.recheckExitDead(nil, "x") // exitDead не стоит — checkExit не вызывается (иначе паника на nil core)
}

// Тревога exit104-dead снимается, как только статус VPN приходит без cause (успешная перепроверка), и тост «Восстановлено» один.
func TestAlertExit104DeadClearsOnceNoDup(t *testing.T) {
	c := &core{alerts: NewAlertSet()}
	k := &sinkRec{}
	c.alerts.AddSink(k)
	c.alertsObserve("vpn", map[string]any{"state": "up", "cause": "exit104", "lock": true})
	c.alertsObserve("vpn", map[string]any{"state": "up"})
	c.alertsObserve("vpn", map[string]any{"state": "up"})
	if len(k.cleared) != 1 || len(c.alerts.List()) != 0 {
		t.Fatalf("cleared=%v list=%+v", k.cleared, c.alerts.List())
	}
}

func TestUpdateFailAlertTextAndOnce(t *testing.T) {
	c := &core{alerts: NewAlertSet()}
	c.alertsObserve("update", map[string]any{"stage": "error", "text": "Обновление не выполнено: DNS не отвечает: github.com"})
	l := c.alerts.List()
	if len(l) != 1 || l[0].Level != AlertWarn || !strings.HasPrefix(l[0].Text, "Не удалось обновить: DNS не отвечает: github.com. Что сделать: ") {
		t.Fatalf("%+v", l)
	}
	// повтор того же события (переподключение) — оповещения ОС нет
	if ch, tt := c.alerts.Set(AlertUpdateFailed, AlertWarn, l[0].Text); ch || tt != nil {
		t.Fatal("повтор не должен давать новое оповещение")
	}
}
