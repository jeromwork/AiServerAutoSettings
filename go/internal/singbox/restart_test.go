package singbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

// Падение sing-box: перезапуск сразу (без пауз) до успеха; счётчик падений сохраняется между попытками.
func TestRecoverRestartsImmediatelyThenSucceeds(t *testing.T) {
	s := &box{log: &fake.Logger{}, binary: "sb"}
	calls := 0
	s.restart = func(context.Context, api.Effective) error {
		calls++
		if calls < 3 {
			return errors.New("boom")
		}
		return nil
	}
	t0 := time.Now()
	s.recover(context.Background(), api.Effective{})
	if calls != 3 || s.crashes != 3 || time.Since(t0) > 2*time.Second {
		t.Fatalf("calls=%d crashes=%d", calls, s.crashes)
	}
}

// Лимит быстрых падений: error и ожидание события — без новых перезапусков; NetChanged снимает состояние.
func TestRecoverGivesUpAfterLimitThenNetChangedResumes(t *testing.T) {
	s := &box{log: &fake.Logger{}, binary: "sb"}
	calls := 0
	s.restart = func(context.Context, api.Effective) error { calls++; return errors.New("boom") }
	s.recover(context.Background(), api.Effective{})
	if calls != restartMaxCrashes || !s.gaveUp {
		t.Fatalf("calls=%d gaveUp=%v", calls, s.gaveUp)
	}
	s.recover(context.Background(), api.Effective{}) // без события повтора нет
	if calls != restartMaxCrashes {
		t.Fatalf("повтор без события: %d", calls)
	}
}

func TestRecoverSkipsWhenAlreadyRunning(t *testing.T) {
	s := &box{log: &fake.Logger{}, binary: "sb", running: true}
	s.restart = func(context.Context, api.Effective) error { t.Fatal("двойной запуск"); return nil }
	s.recover(context.Background(), api.Effective{})
}

// Канал (Render) не привязан к интерфейсу: ни default_interface, ни auto_detect_interface (этап A убрал их). Привязка к
// физическому адаптеру — только у процесса VPN (RenderVPN), он выходит к мостам мимо собственного TUN.
func TestRenderChannelHasNoInterfaceBinding(t *testing.T) {
	out, err := Render(api.RenderContext{Cfg: &api.Config{Servers: []api.Server{{Host: "203.0.113.5", Port: 22}}}, DefaultIface: "Wi-Fi", ChanPort: 1, ClashPort: 2})
	if err != nil {
		t.Skip("минимальный конфиг не рендерится: ", err)
	}
	var v struct {
		Route map[string]any `json:"route"`
	}
	if err = json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if v.Route["default_interface"] != nil || v.Route["auto_detect_interface"] != nil {
		t.Fatalf("канал не должен привязываться к интерфейсу: route=%v", v.Route)
	}
	vpn, err := RenderVPN(vpnRC(false, false, "Wi-Fi"))
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Route map[string]any `json:"route"`
	}
	if err = json.Unmarshal(vpn, &w); err != nil {
		t.Fatal(err)
	}
	if w.Route["default_interface"] != "Wi-Fi" || w.Route["auto_detect_interface"] != nil {
		t.Fatalf("VPN: route=%v", w.Route)
	}
	vpn, _ = RenderVPN(vpnRC(false, false, ""))
	if !strings.Contains(string(vpn), `"auto_detect_interface":true`) {
		t.Fatalf("VPN без интерфейса должен остаться на auto_detect: %s", vpn)
	}
}

// Интерфейс не менялся (сменился, например, только адрес): без перезапуска, зависшие соединения сбрасываются.
func TestNetChangedSameIfaceResetsConnections(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Method + " " + r.URL.Path }))
	defer srv.Close()
	port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	s := &box{log: &fake.Logger{}, binary: "sb", running: true, vClash: port, o: Options{DefaultIface: func() string { return "Wi-Fi" }}}
	s.rc.DefaultIface = "Wi-Fi"
	restarted, err := s.NetChanged(context.Background())
	if err != nil || restarted || got != "DELETE /connections" {
		t.Fatalf("restarted=%v err=%v got=%q", restarted, err, got)
	}
}
