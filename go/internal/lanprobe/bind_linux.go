package lanprobe

import (
	"errors"
	"syscall"
)

// bindControl — SO_BINDTODEVICE по имени адаптера; без прав (EPERM) остаётся привязка к адресу источника.
func bindControl(f Iface) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			e := syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, f.Name)
			if e != nil && !errors.Is(e, syscall.EPERM) && !errors.Is(e, syscall.EACCES) {
				serr = e
			}
		}); err != nil {
			return err
		}
		return serr
	}
}
