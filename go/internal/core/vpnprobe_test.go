package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"remoteagents/internal/api"
)

type addrSb struct {
	api.Singbox
	addr string
	eff  api.Effective
}

func (s *addrSb) ChanAddr() string         { return s.addr }
func (s *addrSb) Ready() <-chan struct{}   { ch := make(chan struct{}); close(ch); return ch }
func (s *addrSb) Effective() api.Effective { return s.eff }

func TestProbeProxy(t *testing.T) {
	c := &core{}
	g := &tunGuard{c: c}
	if g.probeProxy() != nil {
		t.Fatal("без VPN прокси быть не должно")
	}
	c.vsb = &addrSb{addr: "127.0.0.1:18555", eff: api.Effective{VPN: true}}
	u := g.probeProxy()
	if u == nil || u.Host != "127.0.0.1:18555" || u.Scheme != "http" {
		t.Fatalf("прокси: %v", u)
	}
	c.vsb = &addrSb{addr: "127.0.0.1:18555"}
	if g.probeProxy() != nil {
		t.Fatal("VPN не включён — прокси не нужен")
	}
}

type liveSb struct {
	addrSb
	rdy chan struct{}
}

func (s *liveSb) Ready() <-chan struct{} { return s.rdy }

// Проба ждёт готовности процесса VPN событием и берёт ТЕКУЩИЙ адрес входа (порт мог смениться при перезапуске).
func TestProbeUsesCurrentPortAfterReady(t *testing.T) {
	var hits atomic.Int32
	px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(http.StatusNoContent) }))
	defer px.Close()
	sb := &liveSb{addrSb: addrSb{addr: "127.0.0.1:1", eff: api.Effective{VPN: true}}, rdy: make(chan struct{})}
	c := &core{vsb: sb}
	g := &tunGuard{c: c}
	done := make(chan bool)
	// https через прокси = CONNECT; заглушка отвечает 204 — запрос дошёл до прокси, это и проверяем (по старому порту — connection refused)
	go func() {
		if !g.waitVPNReady(context.Background()) {
			done <- false
			return
		}
		_, _ = g.probeOnce(context.Background())
		done <- true
	}()
	select {
	case <-done:
		t.Fatal("проба не дождалась готовности VPN")
	case <-time.After(100 * time.Millisecond):
	}
	gen, was := g.vpnGen()
	sb.addr = strings.TrimPrefix(px.URL, "http://") // перезапуск: новый порт, затем готовность
	close(sb.rdy)
	<-done
	if hits.Load() == 0 {
		t.Fatal("проба пошла по старому порту")
	}
	if _, now := g.vpnGen(); now == was || gen == nil {
		t.Fatal("адрес не обновился")
	}
}
