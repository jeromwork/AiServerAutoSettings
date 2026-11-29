package platform

import "encoding/binary"

// parseNetlink — сообщения netlink (RTM_*LINK/ADDR/ROUTE) в события; неизвестное — Index -1 (считается чужим).
// Порядок байт — родной для ОС (на linux/darwin процессоры нашей сборки little-endian, big-endian ядра тоже читаются через order).
func parseNetlink(buf []byte, order binary.ByteOrder) []netEvent {
	var out []netEvent
	for len(buf) >= 16 {
		l := int(order.Uint32(buf[0:4]))
		typ := order.Uint16(buf[4:6])
		if l < 16 || l > len(buf) {
			break
		}
		pl := buf[16:l]
		ev := netEvent{Index: -1}
		switch typ {
		case 16, 17: // RTM_NEWLINK, RTM_DELLINK: ifinfomsg (16 байт), IFLA_IFNAME=3
			ev.Del = typ == 17
			if len(pl) >= 16 {
				ev.Index = int(int32(order.Uint32(pl[4:8])))
				ev.Name = nlAttrString(pl[16:], 3, order)
			}
		case 20, 21: // RTM_NEWADDR, RTM_DELADDR: ifaddrmsg (8 байт), индекс @4
			if len(pl) >= 8 {
				ev.Index = int(order.Uint32(pl[4:8]))
			}
		case 24, 25: // RTM_NEWROUTE, RTM_DELROUTE: rtmsg (12 байт), RTA_OIF=4
			if len(pl) >= 12 {
				if v, ok := nlAttrU32(pl[12:], 4, order); ok {
					ev.Index = int(v)
				}
			}
		}
		out = append(out, ev)
		a := (l + 3) &^ 3
		if a > len(buf) {
			break
		}
		buf = buf[a:]
	}
	return out
}

func nlAttr(b []byte, want uint16, order binary.ByteOrder) ([]byte, bool) {
	for len(b) >= 4 {
		l := int(order.Uint16(b[0:2]))
		t := order.Uint16(b[2:4]) & 0x3fff
		if l < 4 || l > len(b) {
			return nil, false
		}
		if t == want {
			return b[4:l], true
		}
		a := (l + 3) &^ 3
		if a > len(b) {
			return nil, false
		}
		b = b[a:]
	}
	return nil, false
}

func nlAttrString(b []byte, want uint16, order binary.ByteOrder) string {
	v, ok := nlAttr(b, want, order)
	if !ok {
		return ""
	}
	for i, c := range v {
		if c == 0 {
			return string(v[:i])
		}
	}
	return string(v)
}

func nlAttrU32(b []byte, want uint16, order binary.ByteOrder) (uint32, bool) {
	v, ok := nlAttr(b, want, order)
	if !ok || len(v) < 4 {
		return 0, false
	}
	return order.Uint32(v), true
}

// parseRouteSocket — сообщения routing socket macOS (AF_ROUTE) в события: индекс интерфейса из заголовка; неизвестное — -1.
func parseRouteSocket(buf []byte) []netEvent {
	var out []netEvent
	le := binary.LittleEndian
	for len(buf) >= 4 {
		l := int(le.Uint16(buf[0:2]))
		if l < 4 || l > len(buf) {
			break
		}
		typ := buf[3]
		ev := netEvent{Index: -1}
		switch typ {
		case 0x0e, 0x12, 0x0c, 0x0d, 0x0f, 0x10, 0x13: // IFINFO, IFINFO2, NEWADDR, DELADDR, NEWMADDR, DELMADDR, NEWMADDR2
			if l >= 14 {
				ev.Index = int(le.Uint16(buf[12:14]))
			}
			ev.Del = typ == 0x0d || typ == 0x10
		case 1, 2, 3, 4, 5, 6, 7, 8, 9, 0x0a, 0x0b, 0x11, 0x14: // маршруты: rtm_index @4
			if l >= 6 {
				ev.Index = int(le.Uint16(buf[4:6]))
			}
		}
		out = append(out, ev)
		buf = buf[l:]
	}
	return out
}
