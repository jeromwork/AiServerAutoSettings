package main

import (
	"errors"

	"remoteagents/internal/api"
	"remoteagents/internal/config"
	"remoteagents/internal/core"
)

// Чистая логика значка в трее (без обращения к ОС): выбор адреса для клика, состояние пунктов меню, «одно уведомление на тревогу».

// happierConfigured — Happier включён в конфиге (happier.localWeb). Сам адрес (с ключом входа) собирает только ядро: core.BuildHappierURL.
func happierConfigured(lw *api.LocalWeb) bool { return lw != nil && lw.Enabled }

// clickTarget — что делает клик по значку: открыть Happier (через ядро, с проверкой), а если его нет — страницу состояния.
func clickTarget(lw *api.LocalWeb, page string) (happier bool, target string) {
	if happierConfigured(lw) {
		return true, ""
	}
	return false, page
}

// configProblem — подсказка для пунктов меню, когда конфиг есть, но не читается. "" — проблемы нет (в том числе «конфига ещё нет»).
func configProblem(err error) string {
	switch {
	case err == nil, errors.Is(err, config.ErrNoConfig), errors.Is(err, config.ErrPending):
		return ""
	case errors.Is(err, config.ErrKeyUnreadable):
		return "Конфиг применён другим пользователем Windows"
	}
	m := err.Error()
	if r := []rune(m); len(r) > 120 {
		m = string(r[:120]) + "…"
	}
	return "Конфиг не читается: " + m
}

// menuItemView — вид пункта меню: доступен ли, а если нет — почему (подсказка).
type menuItemView struct {
	Enabled bool
	Tip     string
}

type menuView struct {
	Happier, Page, Disk, VPN, Pause menuItemView
	VPNOn                           bool
}

// buildMenuView решает, какие пункты доступны. coreUp — ядро отвечает; happier — Happier есть в конфиге;
// diskState — состояние Диска ("" — Диск не настроен); vpnMode — режим VPN из ядра ("" — неизвестен).
func buildMenuView(coreUp, happier bool, diskState, vpnMode, cfgErr string) menuView {
	v := menuView{
		Happier: menuItemView{true, "Открыть Happier в браузере"},
		Page:    menuItemView{coreUp, "Открыть страницу состояния и настроек"},
		Disk:    menuItemView{true, "Открыть папку Диска"},
		VPN:     menuItemView{true, "Включить или выключить VPN"},
		Pause:   menuItemView{true, "Приостановить или продолжить работу"},
		VPNOn:   vpnMode != "" && vpnMode != "off",
	}
	if !happier {
		v.Happier = menuItemView{false, "Happier не настроен в конфиге"}
		if cfgErr != "" {
			v.Happier.Tip = cfgErr
		}
	}
	if !coreUp {
		why := "Недоступно: программа ещё запускается"
		v.Page.Tip = why
		v.VPN = menuItemView{false, why}
		v.Pause = menuItemView{false, why}
		if diskState == "" {
			v.Disk = menuItemView{false, why}
		}
		return v
	}
	if diskState == "" {
		v.Disk = menuItemView{false, "Диск не настроен"}
		if cfgErr != "" {
			v.Disk.Tip = cfgErr
		}
	}
	if vpnMode == "" {
		v.VPN = menuItemView{false, "VPN не настроен"}
	}
	return v
}

// alertNotifier выбирает тревоги, о которых нужно сказать уведомлением ОС: уровень «ошибка» (crit), по одному разу на тревогу
// (повтор того же события не шумит; тревога снялась и появилась снова — новое уведомление). Первый набор после подключения к ядру
// только запоминается: старые тревоги не должны всплывать заново при каждом перезапуске значка.
type alertNotifier struct {
	seen   map[string]bool
	seeded bool
}

func (n *alertNotifier) reset() { n.seen, n.seeded = nil, false }

func (n *alertNotifier) fresh(alerts []core.Alert) []core.Alert {
	cur := map[string]bool{}
	var out []core.Alert
	for _, a := range alerts {
		if a.Level != core.AlertCrit {
			continue
		}
		k := a.ID + "|" + a.Level
		cur[k] = true
		if n.seeded && !n.seen[k] {
			out = append(out, a)
		}
	}
	n.seen, n.seeded = cur, true
	return out
}
