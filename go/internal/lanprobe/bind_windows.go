package lanprobe

import "syscall"

const ipUnicastIf = 31 // IP_UNICAST_IF (IPv4: индекс в сетевом порядке байт)

// bindControl — IP_UNICAST_IF по индексу адаптера; не получилось — ошибка (соединение не открывается).
func bindControl(f Iface) func(network, address string, c syscall.RawConn) error {
	idx := uint32(f.Index)
	be := int(idx&0xff)<<24 | int(idx>>8&0xff)<<16 | int(idx>>16&0xff)<<8 | int(idx>>24&0xff)
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, ipUnicastIf, be)
		}); err != nil {
			return err
		}
		return serr
	}
}
