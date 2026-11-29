package channel

import (
	"context"
	"strings"
	"testing"
)

func newFaultChan(t *testing.T) (*chn, *raceSB) {
	good := newSigner(t)
	sb := &raceSB{paddr: map[string]string{"a": sshStub(t, good), "b": sshStub(t, good)}}
	sb.names = []string{"a", "b"}
	return newRaceChan(t, sb, good), sb
}

func TestFaultPathBlocksDialAndOffRestores(t *testing.T) {
	c, sb := newFaultChan(t)
	if err := c.SetFault("a", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.dialPath(context.Background(), sb, "a"); err == nil || !strings.Contains(err.Error(), "fault-injected") {
		t.Fatalf("a: ожидался fault-injected: %v", err)
	}
	cl, _, err := c.dialPath(context.Background(), sb, "b")
	if err != nil {
		t.Fatalf("b не должен быть затронут: %v", err)
	}
	cl.Close()
	if got := c.FaultList(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("list=%v", got)
	}
	if err := c.SetFault("a", false); err != nil {
		t.Fatal(err)
	}
	cl, _, err = c.dialPath(context.Background(), sb, "a")
	if err != nil {
		t.Fatalf("после off: %v", err)
	}
	cl.Close()
	if len(c.FaultList()) != 0 {
		t.Fatalf("list не пуст: %v", c.FaultList())
	}
}

func TestFaultServerBlocksAllPaths(t *testing.T) {
	c, sb := newFaultChan(t)
	if err := c.SetFault(FaultServer, true); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if _, _, err := c.dialPath(context.Background(), sb, n); err == nil || !strings.Contains(err.Error(), "fault-injected") {
			t.Fatalf("%s: ожидался fault-injected: %v", n, err)
		}
	}
	_ = c.SetFault(FaultServer, false)
	cl, _, err := c.dialPath(context.Background(), sb, "a")
	if err != nil {
		t.Fatalf("после off: %v", err)
	}
	cl.Close()
}

func TestFaultUnknownTargetRejected(t *testing.T) {
	c, _ := newFaultChan(t)
	if err := c.SetFault("nope", true); err == nil {
		t.Fatal("неизвестный путь принят")
	}
}
