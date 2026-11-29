package cleanup

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// TunDevice — PnP-устройство класса Net (Windows), как его вернул перечень.
type TunDevice struct {
	InstanceID   string
	FriendlyName string
	Status       string // OK / Unknown / Error / Degraded
	Present      bool
}

// errDeadTunUnsupported — на этой ОС адаптеры PnP не накапливаются (utun/tun исчезают вместе с процессом).
var errDeadTunUnsupported = errors.New("мёртвые TUN-адаптеры не накапливаются на этой ОС")

// selectDeadTun — какие устройства можно удалить: только наши (SWD\WINTUN, имя «sing-tun Tunnel» или наше ra3-*),
// не работающие (Status не OK либо не присутствуют) и не совпадающие с живыми адаптерами live (имена). Чужие (happ-tun и т.п.) — никогда.
func selectDeadTun(devs []TunDevice, liveGUIDs []string) []TunDevice {
	liveSet := map[string]bool{}
	for _, g := range liveGUIDs {
		liveSet[strings.ToLower(strings.Trim(g, "{} "))] = true
	}
	var out []TunDevice
	for _, d := range devs {
		if !strings.HasPrefix(strings.ToUpper(d.InstanceID), `SWD\WINTUN\`) {
			continue
		}
		fn := strings.ToLower(strings.TrimSpace(d.FriendlyName))
		if fn != "sing-tun tunnel" && !strings.HasPrefix(fn, "ra3-") {
			continue
		}
		if strings.EqualFold(d.Status, "OK") && d.Present {
			continue
		}
		id := strings.ToLower(d.InstanceID)
		if i := strings.LastIndexByte(id, '\\'); i >= 0 {
			id = id[i+1:]
		}
		if liveSet[strings.Trim(id, "{}")] {
			continue // у живого адаптера тот же GUID — не трогаем
		}
		out = append(out, d)
	}
	return out
}

// RemoveDeadTunDevices — удалить мёртвые wintun-адаптеры sing-box (Windows; на других ОС — пустой отчёт и не сбой).
// own — имена наших адаптеров (vpn, lan; сейчас для журнала). Вызывать по событиям: перед стартом TUN и при ошибке его открытия.
func RemoveDeadTunDevices(ctx context.Context, own []string) (Report, error) {
	return removeDeadTun(ctx, own)
}

// ownTunName — имя адаптера, которое можно удалять принудительно: только наше ra3-<8 hex>-(vpn|lan).
var ownTunName = regexp.MustCompile(`^ra3-[0-9a-f]{8}-(vpn|lan)$`)

// RemoveTunByName — удалить свой TUN-адаптер по имени (Windows), даже если он числится живым: для адаптера убитого нами же процесса,
// который так и не исчез. Чужие имена отвергаются; вызывать только когда наш sing-box этот адаптер не держит. На других ОС — no-op.
func RemoveTunByName(ctx context.Context, name string) error {
	if !ownTunName.MatchString(name) {
		return errors.New("cleanup: удаление адаптера: имя не наше: " + name)
	}
	return removeTunByName(ctx, name)
}
