package core

import (
	"context"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

type countUpd struct {
	api.Updater
	n int
}

func (u *countUpd) Check(ctx context.Context) (*api.Release, error) {
	u.n++
	return &api.Release{Version: "3.0.9", Build: 9}, nil
}

// Уведомление сервера о выпуске проверяет мимо интервала; обычное событие «канал up» в интервале — нет.
func TestCheckUpdateAvailableForceBypassesGap(t *testing.T) {
	u := &countUpd{}
	c := &core{log: &fake.Logger{}, upd: u, cfg: &api.Config{Update: api.UpdateCfg{Auto: true}}, f: Flags{Version: "dev"}}
	c.checkUpdateAvailable(context.Background(), false)
	c.checkUpdateAvailable(context.Background(), false)
	if u.n != 1 {
		t.Fatalf("без force второй вызов в интервале должен пропускаться, проверок: %d", u.n)
	}
	c.checkUpdateAvailable(context.Background(), true)
	if u.n != 2 {
		t.Fatalf("force должен обходить интервал, проверок: %d", u.n)
	}
}
