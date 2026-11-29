package procwait

import (
	"os/exec"
	"testing"
	"time"
)

func TestDoneClosesOnExit(t *testing.T) {
	cmd := exec.Command("go", "version")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	ch := Done(cmd.Process.Pid)
	_ = cmd.Wait()
	select {
	case <-ch:
	case <-time.After(5 * time.Second): // timer-ok: A тест
		t.Fatal("событие выхода не пришло")
	}
}
