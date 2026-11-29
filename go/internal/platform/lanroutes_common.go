package platform

import (
	"net"

	"remoteagents/internal/api"
	"remoteagents/internal/forward"
)

// LiveRoutes — живая таблица маршрутов IPv4 ПК для решения «что в ЛВС наше, что чужое» (forward.Decide).
// Маршруты через наши адаптеры (ra3-…, на macOS utunN с нашими адресами) помечены Own.
func LiveRoutes() ([]forward.Route, error) {
	refreshOwnFromSystem()
	rs, err := readLiveRoutes()
	if err != nil {
		return nil, err
	}
	return forward.MarkOwn(rs, IsOwnIface), nil
}

// refreshOwnFromSystem — запомнить интерфейсы с нашими адресами TUN (macOS даёт имя utunN сама).
func refreshOwnFromSystem() {
	nis, err := net.Interfaces()
	if err != nil {
		return
	}
	var ifs []api.Iface
	for _, ni := range nis {
		f := api.Iface{Name: ni.Name}
		if as, e := ni.Addrs(); e == nil {
			for _, a := range as {
				f.Addrs = append(f.Addrs, a.String())
			}
		}
		ifs = append(ifs, f)
	}
	RefreshOwnIfaces(ifs)
}
