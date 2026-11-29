//go:build !windows

package platform

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Notify — всплывающее уведомление ОС (неблокирующее: своя горутина, тайм-аут 3 с).
// macOS: osascript; Linux: notify-send; нет утилиты/сеанса — строка в stderr.
func Notify(title, text string) {
	go func() {
		name, args := notifyCmd(runtime.GOOS, title, text)
		if name != "" {
			if _, err := exec.LookPath(name); err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if exec.CommandContext(ctx, name, args...).Run() == nil {
					return
				}
			}
		}
		fmt.Fprintf(os.Stderr, "%s: %s\n", title, text)
	}()
}

// notifyCmd — команда уведомления для ОС; "" — для ОС нет.
func notifyCmd(goos, title, text string) (string, []string) {
	switch goos {
	case "darwin":
		return "osascript", []string{"-e", fmt.Sprintf(`display notification "%s" with title "%s"`, asEscape(text), asEscape(title))}
	case "linux":
		return "notify-send", []string{"--app-name=RemoteAgents", "--", title, text}
	}
	return "", nil
}

// asEscape — текст внутри строки AppleScript: обратная косая, кавычки, переводы строк.
func asEscape(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", " ", "\n", " ").Replace(s)
	return s
}
