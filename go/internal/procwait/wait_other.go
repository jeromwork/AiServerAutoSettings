//go:build !windows && !linux && !darwin

package procwait

func wait(int) {}
