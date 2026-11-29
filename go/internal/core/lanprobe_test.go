package core

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
	"remoteagents/internal/forward"

	"remoteagents/internal/lanprobe"
)

func TestLANForeignText(t *testing.T) {
	for r, want := range map[string]string{
		lanprobe.Same:     "ЛВС клиники идёт через ваш tun0",
		lanprobe.Other:    "Подсеть 10.0.0.0/24 занята другой сетью на ПК — клиника доступна по именам",
		lanprobe.NoAnswer: "tun0 забрал сеть клиники, но не пропускает к ней",
		lanprobe.Unknown:  "Подсеть 10.0.0.0/24 занята на ПК (tun0), проверить нельзя — нет отпечатка в конфиге",
	} {
		if got, _ := lanForeignText("10.0.0.0/24", "tun0", r); got != want {
			t.Errorf("%s: %q", r, got)
		}
	}
	if _, lv := lanForeignText("p", "i", lanprobe.Other); lv != AlertWarn {
		t.Error("other — тревога")
	}
	if _, lv := lanForeignText("p", "i", lanprobe.Same); lv != "" {
		t.Error("same — без тревоги")
	}
}

func TestLANProberUpdate(t *testing.T) {
	cfg := &api.Config{LAN: []api.LANCfg{{Name: "c", TestHost: "10.0.0.1", TestPort: 22, TestHostKeys: []string{"k"},
		Share: api.LANShare{Enabled: true, Subnets: []string{"10.0.0.0/20"}}}}}
	var seen []string
	notified := make(chan struct{}, 4)
	p := &lanProber{cfg: func() *api.Config { return cfg }, log: &fake.Logger{},
		probe: func(_ context.Context, l api.LANCfg, iface string) string {
			seen = append(seen, iface)
			return lanprobe.Other
		},
		notify: func() { notified <- struct{}{} }}
	p.update(context.Background(), []forward.Ceded{{Prefix: netip.MustParsePrefix("10.0.0.0/24"), Iface: "OpenVPN"}})
	select {
	case <-notified:
	case <-time.After(2 * time.Second):
		t.Fatal("нет уведомления")
	}
	st := p.status()
	if len(st) != 1 || st[0].Result != lanprobe.Other || st[0].Level != AlertWarn || len(seen) != 1 || seen[0] != "OpenVPN" {
		t.Fatalf("%+v %v", st, seen)
	}
	// часть вернулась — результат убран
	p.update(context.Background(), nil)
	select {
	case <-notified:
	case <-time.After(2 * time.Second):
		t.Fatal("нет уведомления о снятии")
	}
	if len(p.status()) != 0 {
		t.Fatal("результат не снят")
	}
}
