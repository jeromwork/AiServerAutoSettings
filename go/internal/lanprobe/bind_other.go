//go:build !linux && !darwin && !windows

package lanprobe

import (
	"errors"
	"syscall"
)

func bindControl(Iface) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, _ syscall.RawConn) error {
		return errors.New("lanprobe: платформа не поддерживается")
	}
}
