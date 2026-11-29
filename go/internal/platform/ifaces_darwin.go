//go:build darwin

package platform

import (
	"context"
	"net"
	"os/exec"
	"time"

	"remoteagents/internal/api"
)

// macOS: маршруты по умолчанию — из `netstat -rn -f inet` (без них PhysicalInterface пуст и vpn-direct рядом с чужим utun уходит в петлю).
func listIfaces() ([]api.Iface, error) {
	nis, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	def := darwinDefaultRoutes()
	var out []api.Iface
	for _, ni := range nis {
		f := api.Iface{Name: ni.Name, Up: ni.Flags&net.FlagUp != 0}
		if as, e := ni.Addrs(); e == nil {
			for _, a := range as {
				f.Addrs = append(f.Addrs, a.String())
			}
		}
		if m, ok := def[ni.Name]; ok {
			f.DefaultRoute, f.Metric = true, m
		}
		out = append(out, f)
	}
	return out, nil
}

func darwinDefaultRoutes() map[string]int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "netstat", "-rn", "-f", "inet").Output()
	if err != nil {
		return map[string]int{}
	}
	return parseDarwinDefaults(string(out))
}
