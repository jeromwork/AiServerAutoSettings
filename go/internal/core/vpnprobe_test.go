package core

import (
	"testing"

	"remoteagents/internal/api"
)

type addrSb struct {
	api.Singbox
	addr string
	eff  api.Effective
}

func (s *addrSb) ChanAddr() string         { return s.addr }
func (s *addrSb) Effective() api.Effective { return s.eff }

func TestProbeProxy(t *testing.T) {
	c := &core{}
	g := &tunGuard{c: c}
	if g.probeProxy() != nil {
		t.Fatal("без VPN прокси быть не должно")
	}
	c.vsb = &addrSb{addr: "127.0.0.1:18555", eff: api.Effective{VPN: true}}
	u := g.probeProxy()
	if u == nil || u.Host != "127.0.0.1:18555" || u.Scheme != "http" {
		t.Fatalf("прокси: %v", u)
	}
	c.vsb = &addrSb{addr: "127.0.0.1:18555"}
	if g.probeProxy() != nil {
		t.Fatal("VPN не включён — прокси не нужен")
	}
}
