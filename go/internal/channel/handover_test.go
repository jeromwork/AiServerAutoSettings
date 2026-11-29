package channel

import (
	"context"
	"errors"
	"testing"
	"time"
)

func handoverChn(ms int) *chn {
	c := newPowerChn()
	c.handover = make(chan struct{}, 1)
	c.sb = &selectorSB{names: []string{"ws-sslip", "ssh-direct"}}
	c.started, c.cancel = true, func() {}
	c.set("up", "ws-sslip", "", true)
	if ms > 0 {
		c.lastMs = map[string]int{"ssh-direct": ms, "ws-sslip": 50}
	}
	return c
}

// играет роль session: ждёт handover и отвечает по запросу
func playSession(c *chn, ok bool) {
	go func() {
		<-c.handover
		if rq := c.takeHandoverReq(); rq != nil {
			rq.done <- ok
		}
	}()
}

func TestHandoverDirectOK(t *testing.T) {
	c := handoverChn(30)
	playSession(c, true)
	r := c.HandoverDirect(context.Background())
	if !r.Need || !r.OK || r.From != "ws-sslip" || r.To != "ssh-direct" || r.Skip {
		t.Fatalf("%+v", r)
	}
}

func TestHandoverDirectNoWorkingPathSkips(t *testing.T) {
	c := handoverChn(0) // ssh-direct в замере не отвечал
	r := c.HandoverDirect(context.Background())
	if !r.Need || !r.Skip || r.OK || len(c.handover) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestHandoverDirectNotNeeded(t *testing.T) {
	c := handoverChn(30)
	c.setDirect(true)
	if r := c.HandoverDirect(context.Background()); r.Need {
		t.Fatalf("%+v", r)
	}
	c = handoverChn(30)
	c.set("down", "ws-sslip", "", false)
	if r := c.HandoverDirect(context.Background()); r.Need {
		t.Fatalf("%+v", r)
	}
}

func TestHandoverDirectNotConfirmedTimesOut(t *testing.T) {
	old := handoverLimit
	handoverLimit = 100 * time.Millisecond
	defer func() { handoverLimit = old }()
	c := handoverChn(30) // сессия не отвечает
	t0 := time.Now()
	r := c.HandoverDirect(context.Background())
	if !r.Need || r.OK || r.Skip || r.Why == "" || time.Since(t0) > 2*time.Second {
		t.Fatalf("%+v", r)
	}
	if len(c.handover) != 0 || c.takeHandoverReq() != nil {
		t.Fatal("запрос остался висеть")
	}
}

func TestHandoverDirectDialFailReported(t *testing.T) {
	c := handoverChn(30)
	c.directFn = func(context.Context) (*conn, error) { return nil, errors.New("dial") }
	go func() { // как session: прямой дозвон не удался
		<-c.handover
		rq := c.takeHandoverReq()
		_, err := c.connectDirect(rq.ctx)
		rq.done <- err == nil
	}()
	r := c.HandoverDirect(context.Background())
	if !r.Need || r.OK || r.Why == "" {
		t.Fatalf("%+v", r)
	}
}
