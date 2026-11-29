package platform

import (
	"encoding/binary"
	"testing"

	"remoteagents/internal/api"
)

func nlMsg(typ uint16, body []byte) []byte {
	le := binary.LittleEndian
	b := make([]byte, 16, 16+len(body)+4)
	le.PutUint32(b[0:], uint32(16+len(body)))
	le.PutUint16(b[4:], typ)
	b = append(b, body...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func nlAttrB(t uint16, v []byte) []byte {
	le := binary.LittleEndian
	b := make([]byte, 4, 8+len(v))
	le.PutUint16(b[0:], uint16(4+len(v)))
	le.PutUint16(b[2:], t)
	b = append(b, v...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func linkBody(idx int, name string) []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[4:], uint32(idx))
	return append(b, nlAttrB(3, append([]byte(name), 0))...)
}

func routeBody(oif int) []byte {
	b := make([]byte, 12)
	v := make([]byte, 4)
	binary.LittleEndian.PutUint32(v, uint32(oif))
	return append(b, nlAttrB(4, v)...)
}

func addrBody(idx int) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b[4:], uint32(idx))
	return b
}

// События только про наши адаптеры (ra3-*, в том числе экземпляра убитого процесса) смену сети не дают; про чужие — дают.
func TestNetlinkOwnAdaptersIgnored(t *testing.T) {
	le := binary.LittleEndian
	names := newIfNames(func(i int) string {
		return map[int]string{7: "ra3-deadbeef-lan", 2: "wlan0"}[i]
	})
	var own []byte
	own = append(own, nlMsg(16, linkBody(7, "ra3-deadbeef-lan"))...) // адаптер появился
	own = append(own, nlMsg(20, addrBody(7))...)                     // адрес на нём
	own = append(own, nlMsg(24, routeBody(7))...)                    // маршрут через него
	own = append(own, nlMsg(17, linkBody(7, "ra3-deadbeef-lan"))...) // исчез
	evs := parseNetlink(own, le)
	if len(evs) != 4 || names.anyForeign(evs) {
		t.Fatalf("свои события дали смену сети: %+v", evs)
	}
	// удаление без имени в самом событии: имя берётся из кеша
	evs = parseNetlink(nlMsg(21, addrBody(7)), le)
	if names.anyForeign(evs) {
		t.Fatalf("события удаления своего адаптера по кешу: %+v", evs)
	}
	// чужие: wlan0 и маршрут без интерфейса
	if !names.anyForeign(parseNetlink(nlMsg(20, addrBody(2)), le)) {
		t.Fatal("адрес wlan0 — смена сети")
	}
	if !names.anyForeign(parseNetlink(nlMsg(24, make([]byte, 12)), le)) {
		t.Fatal("маршрут без интерфейса — не угадываем, считаем сменой")
	}
	// пачка: свой + чужой — сигнал
	mix := append(nlMsg(16, linkBody(7, "ra3-deadbeef-lan")), nlMsg(20, addrBody(2))...)
	if !names.anyForeign(parseNetlink(mix, le)) {
		t.Fatal("в пачке есть чужое — сигнал обязателен")
	}
}

// macOS: utunN — наш, если на нём наши адреса (RefreshOwnIfaces); имя выдаёт ОС.
func TestRouteSocketOwnUtunIgnored(t *testing.T) {
	RefreshOwnIfaces([]api.Iface{{Name: "utun9", Addrs: []string{"172.19.8.1/30"}}, {Name: "en0", Addrs: []string{"192.168.1.5/24"}}})
	defer RefreshOwnIfaces([]api.Iface{{Name: "utun9"}})
	if !IsOwnIface("utun9") || IsOwnIface("en0") {
		t.Fatal("своё/чужое определено неверно")
	}
	names := newIfNames(func(i int) string { return map[int]string{9: "utun9", 4: "en0"}[i] })
	msg := func(typ byte, idx int) []byte {
		b := make([]byte, 20)
		binary.LittleEndian.PutUint16(b[0:], 20)
		b[3] = typ
		binary.LittleEndian.PutUint16(b[12:], uint16(idx))
		if typ < 0x0c {
			binary.LittleEndian.PutUint16(b[4:], uint16(idx))
		}
		return b
	}
	if names.anyForeign(parseRouteSocket(append(msg(0x0e, 9), msg(0x0c, 9)...))) {
		t.Fatal("события нашего utun дали смену сети")
	}
	if !names.anyForeign(parseRouteSocket(msg(0x0c, 4))) {
		t.Fatal("адрес en0 — смена сети")
	}
	RefreshOwnIfaces([]api.Iface{{Name: "utun9", Addrs: []string{"10.0.0.2/24"}}}) // имя переиспользовано чужим
	if IsOwnIface("utun9") {
		t.Fatal("имя без наших адресов должно быть забыто")
	}
}
