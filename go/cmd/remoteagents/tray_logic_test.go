package main

import (
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/core"
)

func TestClickTarget(t *testing.T) {
	page := "http://127.0.0.1:9/?t=x"
	cases := []struct {
		lw   *api.LocalWeb
		want string
	}{
		{nil, page},
		{&api.LocalWeb{Enabled: false, Port: 5000}, page},
		{&api.LocalWeb{Enabled: true}, defaultHappierURL},
		{&api.LocalWeb{Enabled: true, Port: 5000}, "http://127.0.0.1:5000"},
	}
	for i, c := range cases {
		if got := clickTarget(c.lw, page); got != c.want {
			t.Errorf("%d: %q, ждали %q", i, got, c.want)
		}
	}
}

func TestMenuView(t *testing.T) {
	v := buildMenuView(false, "", "", "")
	if v.Page.Enabled || v.VPN.Enabled || v.Pause.Enabled || v.Disk.Enabled || v.Happier.Enabled || v.Disk.Tip == "" {
		t.Fatalf("без ядра всё серое, с причиной: %+v", v)
	}
	v = buildMenuView(true, defaultHappierURL, "ok", "auto")
	if !v.Happier.Enabled || !v.Page.Enabled || !v.Disk.Enabled || !v.VPN.Enabled || !v.VPNOn {
		t.Fatalf("всё доступно: %+v", v)
	}
	v = buildMenuView(true, "", "", "off")
	if v.Happier.Enabled || v.Disk.Enabled || v.VPNOn || !v.VPN.Enabled || v.Happier.Tip == "" {
		t.Fatalf("нет Happier и Диска, VPN выключен: %+v", v)
	}
}

func TestAlertNotifierOncePerAlert(t *testing.T) {
	var n alertNotifier
	crit := core.Alert{ID: "a", Level: core.AlertCrit, Text: "x"}
	warn := core.Alert{ID: "w", Level: core.AlertWarn, Text: "w"}
	if got := n.fresh([]core.Alert{crit}); len(got) != 0 {
		t.Fatal("первый набор после подключения — только запомнить")
	}
	if got := n.fresh([]core.Alert{crit, warn}); len(got) != 0 {
		t.Fatalf("повтор и предупреждение не уведомляют: %+v", got)
	}
	nb := core.Alert{ID: "b", Level: core.AlertCrit, Text: "y"}
	if got := n.fresh([]core.Alert{crit, nb}); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("новая тревога — одно уведомление: %+v", got)
	}
	if got := n.fresh([]core.Alert{crit, nb}); len(got) != 0 {
		t.Fatal("повтор")
	}
	n.fresh(nil)
	if got := n.fresh([]core.Alert{crit}); len(got) != 1 {
		t.Fatal("снялась и появилась снова — уведомить")
	}
}
