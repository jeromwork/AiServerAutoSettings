//go:build !windows

package install

import "os"

// Linux/macOS: system unit и LaunchDaemon пишутся в системные каталоги — нужен root.
func canRegister() bool { return os.Geteuid() == 0 }
