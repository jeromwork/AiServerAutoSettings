//go:build windows

package platform

import (
	"context"
	"net"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Системные уведомления IP Helper: смена интерфейсов, адресов, маршрутов. Без опроса.
var (
	iphlpapi         = windows.NewLazySystemDLL("iphlpapi.dll")
	pNotifyIf        = iphlpapi.NewProc("NotifyIpInterfaceChange")
	pNotifyRoute     = iphlpapi.NewProc("NotifyRouteChange2")
	pNotifyAddr      = iphlpapi.NewProc("NotifyUnicastIpAddressChange")
	pCancelNotify    = iphlpapi.NewProc("CancelMibChangeNotify2")
	pLuidToAlias     = iphlpapi.NewProc("ConvertInterfaceLuidToAlias")
	pIndexToLuid     = iphlpapi.NewProc("ConvertInterfaceIndexToLuid")
	cbOnce           sync.Once
	cbIf, cbRt, cbAd uintptr
	subMu            sync.Mutex
	subs             = map[int]*sub{}
	subSeq           int
	luidMu           sync.Mutex
	luidNames        = map[uint64]string{} // NET_LUID -> имя интерфейса: у удалённого интерфейса имя уже не спросить
)

type sub struct {
	ch     chan struct{}
	filter bool // true: события про наши адаптеры не передаются
}

// Смещения полей в строках MIB (x86 и x64 одинаково: NET_LUID выровнен на 8).
const (
	rowIfLuid    = 8  // MIB_IPINTERFACE_ROW: Family(2)+pad, InterfaceLuid
	rowRouteLuid = 0  // MIB_IPFORWARD_ROW2: InterfaceLuid первым
	rowAddrLuid  = 32 // MIB_UNICASTIPADDRESS_ROW: SOCKADDR_INET(28)+pad, InterfaceLuid
)

func luidName(luid uint64) string {
	var buf [257]uint16 // IF_MAX_STRING_SIZE+1
	if r, _, _ := pLuidToAlias.Call(uintptr(unsafe.Pointer(&luid)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); r == 0 {
		n := windows.UTF16ToString(buf[:])
		if n != "" {
			luidMu.Lock()
			luidNames[luid] = n
			luidMu.Unlock()
			return n
		}
	}
	luidMu.Lock()
	defer luidMu.Unlock()
	return luidNames[luid]
}

func preloadLuids() {
	nis, err := net.Interfaces()
	if err != nil {
		return
	}
	for _, ni := range nis {
		var luid uint64
		if r, _, _ := pIndexToLuid.Call(uintptr(ni.Index), uintptr(unsafe.Pointer(&luid))); r == 0 {
			luidMu.Lock()
			luidNames[luid] = ni.Name
			luidMu.Unlock()
		}
	}
}

func rowOwn(row unsafe.Pointer, off uintptr) bool {
	if row == nil {
		return false
	}
	luid := *(*uint64)(unsafe.Add(row, off))
	return luid != 0 && IsOwnIface(luidName(luid))
}

func fanout(own bool) {
	subMu.Lock()
	for _, s := range subs {
		if own && s.filter {
			continue
		}
		select {
		case s.ch <- struct{}{}:
		default:
		}
	}
	subMu.Unlock()
}

// WatchNet — события смены сети (интерфейсы/адреса/маршруты) без событий про наши адаптеры (ra3-…): их подъём и снятие делаем
// мы сами. Канал с буфером 1, события сливаются; закрывается с ctx.
func WatchNet(ctx context.Context) <-chan struct{} { return watchNet(ctx, true) }

// WatchIfaces — то же без фильтра: любое изменение, включая наши адаптеры (ожидание исчезновения своего адаптера).
func WatchIfaces(ctx context.Context) <-chan struct{} { return watchNet(ctx, false) }

func watchNet(ctx context.Context, filter bool) <-chan struct{} {
	out := make(chan struct{}, 1)
	cbOnce.Do(func() { // слот callback не освобождается: создаём по одному на процесс
		preloadLuids()
		cbIf = syscall.NewCallback(func(_, row unsafe.Pointer, _ uintptr) uintptr { fanout(rowOwn(row, rowIfLuid)); return 0 })
		cbRt = syscall.NewCallback(func(_, row unsafe.Pointer, _ uintptr) uintptr { fanout(rowOwn(row, rowRouteLuid)); return 0 })
		cbAd = syscall.NewCallback(func(_, row unsafe.Pointer, _ uintptr) uintptr { fanout(rowOwn(row, rowAddrLuid)); return 0 })
	})
	subMu.Lock()
	subSeq++
	id := subSeq
	subs[id] = &sub{ch: out, filter: filter}
	subMu.Unlock()
	var hs []uintptr
	reg := func(p *windows.LazyProc, cb uintptr) {
		var h uintptr
		// (Family, Callback, Context, InitialNotification, *Handle); NotifyRouteChange2 и NotifyUnicastIpAddressChange — то же.
		if r, _, _ := p.Call(0, cb, 0, 0, uintptr(unsafe.Pointer(&h))); r == 0 {
			hs = append(hs, h)
		}
	}
	reg(pNotifyIf, cbIf)
	reg(pNotifyRoute, cbRt)
	reg(pNotifyAddr, cbAd)
	go func() {
		<-ctx.Done()
		for _, h := range hs {
			_, _, _ = pCancelNotify.Call(h)
		}
		subMu.Lock()
		delete(subs, id)
		subMu.Unlock()
		close(out)
	}()
	return out
}
