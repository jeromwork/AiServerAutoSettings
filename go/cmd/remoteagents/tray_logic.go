package main

import (
	"fmt"

	"remoteagents/internal/api"
	"remoteagents/internal/core"
)

// Чистая логика значка в трее (без обращения к ОС): выбор адреса для клика, состояние пунктов меню, «одно уведомление на тревогу».

// defaultHappierURL — адрес Happier на этом компьютере, если в конфиге порт не указан.
const defaultHappierURL = "http://127.0.0.1:47831"

// happierURL — адрес Happier из конфига (happier.localWeb); "" — Happier в конфиге нет или выключен.
func happierURL(lw *api.LocalWeb) string {
	if lw == nil || !lw.Enabled {
		return ""
	}
	if lw.Port > 0 {
		return fmt.Sprintf("http://127.0.0.1:%d", lw.Port)
	}
	return defaultHappierURL
}

// clickTarget — что открывает клик по значку: Happier, а если его нет — страницу состояния.
func clickTarget(lw *api.LocalWeb, page string) string {
	if u := happierURL(lw); u != "" {
		return u
	}
	return page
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

// buildMenuView решает, какие пункты доступны. coreUp — ядро отвечает; happier — адрес Happier ("" — нет);
// diskState — состояние Диска ("" — Диск не настроен); vpnMode — режим VPN из ядра ("" — неизвестен).
func buildMenuView(coreUp bool, happier, diskState, vpnMode string) menuView {
	v := menuView{
		Happier: menuItemView{true, "Открыть Happier в браузере"},
		Page:    menuItemView{coreUp, "Открыть страницу состояния и настроек"},
		Disk:    menuItemView{true, "Открыть папку Диска"},
		VPN:     menuItemView{true, "Включить или выключить VPN"},
		Pause:   menuItemView{true, "Приостановить или продолжить работу"},
		VPNOn:   vpnMode != "" && vpnMode != "off",
	}
	if happier == "" {
		v.Happier = menuItemView{false, "Happier не настроен в конфиге"}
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
