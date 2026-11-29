package core

import "testing"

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
		{"up", false, nil, "green", "RemoteAgents: канал подключён (p)"},
		{"up", false, warn, "yellow", "RemoteAgents: предупреждение"},
		{"up", false, crit, "red", "RemoteAgents: авария"},
		{"down", false, warn, "red", "RemoteAgents: предупреждение"},
		{"connecting", false, nil, "yellow", "RemoteAgents: подключение канала"},
		{"", false, nil, "gray", "RemoteAgents: ожидание ядра"},
		{"up", true, nil, "gray", "RemoteAgents: пауза"},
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
