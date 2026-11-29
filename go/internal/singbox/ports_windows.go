//go:build windows

package singbox

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

var excludedRe = regexp.MustCompile(`(?m)^\s*(\d+)\s+(\d+)`)

// platformExcludedPorts — исключённые диапазоны TCP и UDP (netsh); ошибка netsh — пусто (дальше решает реальный bind).
func platformExcludedPorts() []portRange {
	var out []portRange
	for _, proto := range []string{"tcp", "udp"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // timer-ok: A дедлайн одного вызова netsh
		cmd := exec.CommandContext(ctx, "netsh", "int", "ipv4", "show", "excludedportrange", "protocol="+proto)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
		b, err := cmd.Output()
		cancel()
		if err != nil {
			continue
		}
		for _, m := range excludedRe.FindAllStringSubmatch(string(b), -1) {
			lo, e1 := strconv.Atoi(m[1])
			hi, e2 := strconv.Atoi(m[2])
			if e1 == nil && e2 == nil {
				out = append(out, portRange{lo, hi})
			}
		}
	}
	return out
}
