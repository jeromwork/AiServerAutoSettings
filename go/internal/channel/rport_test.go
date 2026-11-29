package channel

import (
	"errors"
	"net"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestRportPrefStableAndInRange(t *testing.T) {
	a, b := defaultRports("Noutbuk-v3"), defaultRports("Noutbuk-v3")
	if a != b || a.pref < a.first || a.pref >= a.first+a.count {
		t.Fatalf("pref нестабилен или вне диапазона: %+v %+v", a, b)
	}
	// то же значение считает сервер: python3 -c "import zlib;print(13000+zlib.crc32(b'Noutbuk-v3')%7000)"
	if a.pref != 15373 {
		t.Fatalf("pref %d != 15373 (расхождение с ra_lab.py)", a.pref)
	}
}

func TestParseRports(t *testing.T) {
	ri, ok := parseRports("noise\nRALAB-RPORTS 14000 20 14005\n")
	if !ok || ri != (rportInfo{14000, 20, 14005}) {
		t.Fatalf("%+v %v", ri, ok)
	}
	for _, bad := range []string{"", "RALAB-RPORTS 1 2", "RALAB-RPORTS 14000 20 15000", "RALAB-RPORTS 14000 0 14000", "RALAB-RPORTS x 1 1"} {
		if _, ok := parseRports(bad); ok {
			t.Fatalf("принято: %q", bad)
		}
	}
}

var errDenied = errors.New("ssh: tcpip-forward request denied by peer")

func TestListenRportsStartsAtPrefThenNext(t *testing.T) {
	ri := rportInfo{100, 5, 103}
	var tried []string
	busy := map[string]bool{"127.0.0.1:103": true, "127.0.0.1:104": true}
	l, port, err := listenRports("pc", ri, func(addr string) (net.Listener, error) {
		tried = append(tried, addr)
		if busy[addr] {
			return nil, errDenied
		}
		return nil, nil
	})
	if err != nil || l != nil || port != 100 || strings.Join(tried, ",") != "127.0.0.1:103,127.0.0.1:104,127.0.0.1:100" {
		t.Fatalf("port=%d err=%v tried=%v", port, err, tried)
	}
}

func TestListenRportsExhaustedClearError(t *testing.T) {
	_, _, err := listenRports("pc", rportInfo{100, 3, 100}, func(string) (net.Listener, error) { return nil, errDenied })
	if err == nil || !strings.Contains(err.Error(), "все 3 портов 100-102") || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("%v", err)
	}
}

func TestListenRportsConnectionErrorStopsAtOnce(t *testing.T) {
	n := 0
	_, _, err := listenRports("pc", rportInfo{100, 60, 100}, func(string) (net.Listener, error) { n++; return nil, errors.New("EOF") })
	if n != 1 || err == nil || !strings.Contains(err.Error(), "соединение потеряно") {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

// Handover: пока своя сессия жива (c.client != nil), establish не вызывает cleanStale (иначе evict убил бы живую старую до подъёма новой).
func TestEstablishSkipsCleanStaleOnHandover(t *testing.T) {
	src, err := os.ReadFile("channel.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`if c\.current\(\) == nil \{[^\n]*\n\t\tc\.cleanStale\(cl\)\n\t\}`).Match(src) {
		t.Fatal("cleanStale в establish должен вызываться только без живой своей сессии")
	}
}
