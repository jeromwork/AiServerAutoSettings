//go:build linux || darwin

package supervise

import (
	"errors"
	"os"
	"path/filepath"
	"remoteagents/internal/fsx"

	"golang.org/x/sys/unix"

	"remoteagents/internal/api"
)

func lockFile(path string) (func(), error) { return lockFileMode(path, false) }

// lockFileWait — блокирующий захват: возвращается, когда замок освободили (событие ОС, не опрос).
func lockFileWait(path string) (func(), error) { return lockFileMode(path, true) }

func lockFileMode(path string, wait bool) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	how := unix.LOCK_EX
	if !wait {
		how |= unix.LOCK_NB
	}
	if err := unix.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, api.ErrBusy
		}
		return nil, err
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}

func replaceFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return syncParent(to)
}

func removeFile(path string) error {
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return syncParent(path)
}

func syncParent(path string) error {
	return fsx.SyncDir(filepath.Dir(path))
}
