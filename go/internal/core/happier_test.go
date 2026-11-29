package core

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

const testKey = "ABCDE-FGHIJ-KLMNO-PQRST-UVWXY-23456-72ABC-DEFGH-IJKLM-NOPQR-SA"

type happierLog struct {
	fake.Logger
	mu  sync.Mutex
	buf []string
}

func (l *happierLog) rec(e string, kv ...any) {
	l.mu.Lock()
	l.buf = append(l.buf, e+fmt.Sprint(kv...))
	l.mu.Unlock()
}
func (l *happierLog) Info(e string, kv ...any)  { l.rec(e, kv...) }
func (l *happierLog) Warn(e string, kv ...any)  { l.rec(e, kv...) }
func (l *happierLog) Error(e string, kv ...any) { l.rec(e, kv...) }

func happierCore(t *testing.T, port int, withKey bool) (*core, *happierLog) {
	t.Helper()
	lg := &happierLog{}
	c := &core{alerts: NewAlertSet(), log: lg, p: api.Paths{State: t.TempDir()}}
	c.cfg = &api.Config{}
	c.cfg.Happier.LocalWeb = &api.LocalWeb{Enabled: true, Port: port, ServerPort: 1}
	if withKey {
		c.cfg.Happier.KeySecret = "happier-key"
		b, _ := json.Marshal(strings.ToLower(testKey))
		c.cfg.Paths.Secrets = map[string]json.RawMessage{"happier-key": b}
	}
	return c, lg
}

func healthServer(t *testing.T, ok bool) int {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_remoteagents/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(fmt.Sprintf(`{"ok":%v}`, ok)))
	}))
	t.Cleanup(srv.Close)
	_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n, _ := strconv.Atoi(p)
	return n
}

func deadPort(t *testing.T) int {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	n := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return n
}

func TestBuildHappierURL(t *testing.T) {
	if got := BuildHappierURL(5000, ""); got != "http://127.0.0.1:5000/" {
		t.Fatal(got)
	}
	if got := BuildHappierURL(0, testKey); got != "http://127.0.0.1:47831/#ra-login="+testKey {
		t.Fatal(got)
	}
}

func TestHappierURLKeyAndNoKey(t *testing.T) {
	p := healthServer(t, true)
	c, lg := happierCore(t, p, true)
	u, err := c.HappierURL()
	if err != nil || u != BuildHappierURL(p, testKey) {
		t.Fatalf("%q %v", u, err)
	}
	c2, _ := happierCore(t, p, false)
	if u, err := c2.HappierURL(); err != nil || strings.Contains(u, "#") {
		t.Fatalf("%q %v", u, err)
	}
	for _, l := range lg.buf {
		if strings.Contains(l, testKey) {
			t.Fatal("ключ в журнале")
		}
	}
}

func TestHappierDownNoOpenAndAlert(t *testing.T) {
	c, lg := happierCore(t, deadPort(t), true)
	u, err := c.HappierURL()
	if err == nil || u != "" || err.Error() != "Happier на сервере не отвечает" {
		t.Fatalf("%q %v", u, err)
	}
	if _, ok := c.alerts.m[AlertHappierDown]; !ok {
		t.Fatal("нет тревоги")
	}
	// не ok:true — тоже «не отвечает»
	c3, _ := happierCore(t, healthServer(t, false), true)
	if _, err := c3.HappierURL(); err == nil {
		t.Fatal("ok:false принят")
	}
	for _, l := range lg.buf {
		if strings.Contains(l, testKey) {
			t.Fatal("ключ в журнале")
		}
	}
}

func TestHappierNotConfigured(t *testing.T) {
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}, p: api.Paths{State: t.TempDir()}}
	if _, err := c.HappierURL(); err == nil || err.Error() != "Happier не настроен в конфиге" {
		t.Fatal(err)
	}
}

func TestHappierOpenOnce(t *testing.T) {
	p := healthServer(t, true)
	c, _ := happierCore(t, p, true)
	if _, ok := c.HappierOpenOnce(); ok {
		t.Fatal("без флага открыто")
	}
	c.markHappierOpen()
	u, ok := c.HappierOpenOnce()
	if !ok || u != BuildHappierURL(p, testKey) {
		t.Fatalf("%q %v", u, ok)
	}
	if _, ok := c.HappierOpenOnce(); ok {
		t.Fatal("открыто второй раз")
	}
	// не отвечает: флаг остаётся, потом откроется
	c2, _ := happierCore(t, deadPort(t), true)
	c2.markHappierOpen()
	if _, ok := c2.HappierOpenOnce(); ok {
		t.Fatal("открыто без ответа")
	}
	if _, err := os.Stat(c2.pendingPath()); err != nil {
		t.Fatal("флаг потерян")
	}
	c2.cfg.Happier.LocalWeb.Port = p
	if _, ok := c2.HappierOpenOnce(); !ok {
		t.Fatal("повтор не открыл")
	}
	// Happier нет в конфиге: флаг снимается
	c3 := &core{alerts: NewAlertSet(), log: &fake.Logger{}, p: api.Paths{State: t.TempDir()}}
	c3.markHappierOpen()
	if _, ok := c3.HappierOpenOnce(); ok {
		t.Fatal("открыто без конфига")
	}
	if _, err := os.Stat(c3.pendingPath()); err == nil {
		t.Fatal("флаг не снят")
	}
}
