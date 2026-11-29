//go:build linux

package platform

import (
	"context"
	"os"
	"os/exec"
	"time"

	"remoteagents/internal/forward"
)

// readLiveRoutes — `ip -j -4 route show table all` (все таблицы, в том числе policy-таблицы чужих VPN и sing-box);
// нет утилиты ip — только основная таблица из /proc/net/route.
func readLiveRoutes() ([]forward.Route, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "ip", "-j", "-4", "route", "show", "table", "all").Output(); err == nil {
		if rs, e := forward.ParseLinuxRoutes(out); e == nil {
			return rs, nil
		}
	}
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil, err
	}
	var rs []forward.Route
	for _, r := range parseProcNetRoute(string(data)) {
		rs = append(rs, forward.Route{Prefix: r.Prefix, Iface: r.Iface})
	}
	return rs, nil
}
