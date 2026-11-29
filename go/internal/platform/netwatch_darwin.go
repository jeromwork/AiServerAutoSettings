//go:build darwin

package platform

import (
	"context"
	"net"
	"os"
	"syscall"
)

// WatchNet — события routing socket (AF_ROUTE): смена адресов, интерфейсов, маршрутов — без событий про наши собственные TUN
// (utunN с нашими адресами, см. RefreshOwnIfaces; ra3-…): их подъём и снятие делаем мы сами. Канал с буфером 1,
// события сливаются; закрывается при ctx.Done или ошибке сокета.
func WatchNet(ctx context.Context) <-chan struct{} { return watchNet(ctx, true) }

// WatchIfaces — то же без фильтра (ожидание исчезновения своего адаптера).
func WatchIfaces(ctx context.Context) <-chan struct{} { return watchNet(ctx, false) }

func ifaceNameByIndex(i int) string {
	if nif, err := net.InterfaceByIndex(i); err == nil {
		return nif.Name
	}
	return ""
}

func watchNet(ctx context.Context, filter bool) <-chan struct{} {
	out := make(chan struct{}, 1)
	fd, err := syscall.Socket(syscall.AF_ROUTE, syscall.SOCK_RAW, 0)
	if err != nil {
		close(out)
		return out
	}
	syscall.CloseOnExec(fd)
	names := newIfNames(ifaceNameByIndex)
	if filter {
		if nis, e := net.Interfaces(); e == nil {
			for _, n := range nis {
				names.name(netEvent{Index: n.Index, Name: n.Name})
			}
		}
	}
	f := os.NewFile(uintptr(fd), "route")
	go func() { <-ctx.Done(); _ = f.Close() }()
	go func() {
		defer close(out)
		buf := make([]byte, 1<<16)
		for {
			n, err := f.Read(buf)
			if err != nil {
				return
			}
			if n > 0 {
				if filter && !names.anyForeign(parseRouteSocket(buf[:n])) {
					continue
				}
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out
}
