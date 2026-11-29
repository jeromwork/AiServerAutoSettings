package singbox

import "testing"

func TestTapClassify(t *testing.T) {
	var got []string
	tp := &tap{on: func(k string) { got = append(got, k) }}
	tp.Write([]byte("INFO inbound/direct[in-chan]: ok\nERROR [1 2s] connection: open using outbound/vless[x]: dial tcp: i/o timeout\nINFO network changed, upda"))
	tp.Write([]byte("ted default interface\nWARN network changed\n"))
	if len(got) != 3 || got[0] != EvOutboundError || got[2] != EvNetworkChanged {
		t.Fatalf("got %v", got)
	}
}

// Каждый запуск sing-box пишет «updated default interface» ДО «sing-box started» — это собственный старт, не смена сети.
func TestTapIgnoresStartupNetworkLine(t *testing.T) {
	var got []string
	tp := &tap{on: func(k string) { got = append(got, k) }, gate: true}
	tp.Write([]byte("INFO[0000] network: updated default interface Wi-Fi, index 12\nINFO[0000] sing-box started (0.1s)\n"))
	if len(got) != 0 {
		t.Fatalf("старт принят за смену сети: %v", got)
	}
	tp.Write([]byte("INFO[0100] network: updated default interface Ethernet, index 3\n"))
	if len(got) != 1 || got[0] != EvNetworkChanged {
		t.Fatalf("настоящая смена после старта потеряна: %v", got)
	}
}
