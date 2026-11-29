package procwait

import "golang.org/x/sys/unix"

func wait(pid int) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return // процесса нет (или ядро без pidfd — не ждём)
	}
	defer unix.Close(fd)
	for {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, -1); err != unix.EINTR {
			return
		}
	}
}
