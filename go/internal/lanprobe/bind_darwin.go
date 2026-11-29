package lanprobe

import "syscall"

const ipBoundIf = 25 // IP_BOUND_IF

// bindControl — IP_BOUND_IF по индексу адаптера; не получилось — ошибка (соединение не открывается).
func bindControl(f Iface) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, ipBoundIf, f.Index)
		}); err != nil {
			return err
		}
		return serr
	}
}
