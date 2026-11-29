// Package procwait — событие «процесс вышел» без опроса: прежнее ядро при handover ещё может держать адаптеры TUN.
package procwait

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Done — канал закрывается, когда процесс pid вышел (или его нет/нельзя открыть). Реализация по ОС ждёт событие ядра ОС.
func Done(pid int) <-chan struct{} {
	ch := make(chan struct{})
	if pid <= 0 || pid == os.Getpid() {
		close(ch)
		return ch
	}
	go func() {
		defer close(ch)
		wait(pid)
	}()
	return ch
}

// ClaimCore записывает pid этого ядра в файл state и возвращает событие выхода прежнего ядра (nil — прежнего нет).
func ClaimCore(stateDir string) <-chan struct{} {
	path := filepath.Join(stateDir, "core.pid")
	var prev int
	if b, err := os.ReadFile(path); err == nil {
		prev, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
	if prev <= 0 || prev == os.Getpid() {
		return nil
	}
	return Done(prev)
}
