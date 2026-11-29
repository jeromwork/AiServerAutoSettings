package procwait

import "golang.org/x/sys/unix"

func wait(pid int) {
	kq, err := unix.Kqueue()
	if err != nil {
		return
	}
	defer unix.Close(kq)
	ev := []unix.Kevent_t{{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}}
	out := make([]unix.Kevent_t, 1)
	for {
		n, err := unix.Kevent(kq, ev, out, nil)
		if err == unix.EINTR {
			continue
		}
		_ = n
		return // ESRCH при регистрации — процесса уже нет; иначе событие выхода
	}
}
