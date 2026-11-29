package cleanup

import "testing"

func TestSelectDeadTun(t *testing.T) {
	devs := []TunDevice{
		{`SWD\WINTUN\{AAA}`, "sing-tun Tunnel", "Unknown", false},         // мёртвое наше
		{`SWD\WINTUN\{BBB}`, "sing-tun Tunnel", "OK", true},               // живое
		{`SWD\WINTUN\{CCC}`, "Wintun Userspace Tunnel", "Unknown", false}, // чужое (happ-tun)
		{`SWD\WINTUN\{DDD}`, "ra3-abcdef01-vpn", "Error", true},           // наше с ошибкой
		{`PCI\VEN_8086`, "sing-tun Tunnel", "Unknown", false},             // не wintun
		{`SWD\WINTUN\{EEE}`, "sing-tun Tunnel", "Unknown", true},          // мёртвое, но GUID у живого адаптера
	}
	got := selectDeadTun(devs, []string{"{eee}"})
	if len(got) != 2 || got[0].InstanceID != `SWD\WINTUN\{AAA}` || got[1].InstanceID != `SWD\WINTUN\{DDD}` {
		t.Fatalf("got %+v", got)
	}
}
