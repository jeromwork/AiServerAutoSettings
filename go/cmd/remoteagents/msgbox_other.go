//go:build !windows

package main

import (
	"fmt"

	"remoteagents/internal/platform"
)

// showError — уведомление ОС (osascript/notify-send), нет утилиты — stderr.
func showError(msg string) { platform.Notify("RemoteAgents", msg) }

// showInfo — итог действия в stdout и уведомление ОС.
func showInfo(msg string) {
	fmt.Println(msg)
	platform.Notify("RemoteAgents", msg)
}
