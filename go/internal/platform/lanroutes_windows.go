//go:build windows

package platform

import (
	"fmt"
	"net"
	"net/netip"
	"unsafe"

	"remoteagents/internal/forward"
)

var (
	pGetForwardTable2 = iphlpapi.NewProc("GetIpForwardTable2")
	pFreeMibTable     = iphlpapi.NewProc("FreeMibTable")
)

// Смещения MIB_IPFORWARD_ROW2 (104 байта): InterfaceIndex@8, DestinationPrefix = SOCKADDR_INET@12 + PrefixLength@40.
// MIB_IPFORWARD_TABLE2: NumEntries@0, Table@8.
const (
	fwRowSize   = 104
	fwRowIndex  = 8
	fwRowAddr   = 12 + 4 // sin_addr в SOCKADDR_IN
	fwRowPrefix = 40
)

// readLiveRoutes — GetIpForwardTable2(AF_INET); Iface — понятное имя адаптера (Alias).
func readLiveRoutes() ([]forward.Route, error) {
	var tbl unsafe.Pointer
	if r, _, _ := pGetForwardTable2.Call(2, uintptr(unsafe.Pointer(&tbl))); r != 0 || tbl == nil {
		return nil, fmt.Errorf("platform: GetIpForwardTable2: %d", r)
	}
	defer pFreeMibTable.Call(uintptr(tbl))
	names := map[int]string{}
	if nis, err := net.Interfaces(); err == nil {
		for _, ni := range nis {
			names[ni.Index] = ni.Name
		}
	}
	n := int(*(*uint32)(tbl))
	var out []forward.Route
	for i := 0; i < n; i++ {
		row := unsafe.Add(tbl, 8+i*fwRowSize)
		idx := int(*(*uint32)(unsafe.Add(row, fwRowIndex)))
		var a [4]byte
		copy(a[:], unsafe.Slice((*byte)(unsafe.Add(row, fwRowAddr)), 4))
		bits := int(*(*uint8)(unsafe.Add(row, fwRowPrefix)))
		p, err := netip.AddrFrom4(a).Prefix(bits)
		if err != nil {
			continue
		}
		out = append(out, forward.Route{Prefix: p, Iface: names[idx]})
	}
	return out, nil
}
