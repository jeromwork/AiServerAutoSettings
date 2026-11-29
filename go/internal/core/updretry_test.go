package core

import (
	"context"
	"errors"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

type failFetchUpd struct {
	api.Updater
	checks, fetches int
	newer           bool
}

func (u *failFetchUpd) Check(ctx context.Context) (*api.Release, error) {
	u.checks++
	return &api.Release{Version: "3.0.9", Build: 9}, nil
}
func (u *failFetchUpd) Fetch(ctx context.Context, r api.Release) (string, error) {
	u.fetches++
	return "", errors.New("нет данных от источника в течение 30 с")
}

func newUpdCore(t *testing.T, u api.Updater) *core {
	return &core{log: &fake.Logger{}, upd: u, p: api.NewPaths(t.TempDir()), cfg: &api.Config{Update: api.UpdateCfg{Auto: true}}, f: Flags{Version: "3.0.1"}}
}

// Скачивание не удалось: lockOp свободен, флаг повтора стоит, окно не израсходовано, повтор идёт без окна.
func TestUpdateFetchFailureRetriesWithoutGap(t *testing.T) {
	u := &failFetchUpd{}
	c := newUpdCore(t, u)
	c.checkUpdateAvailable(context.Background(), false)
	if u.fetches != 1 || !c.updRetry.Load() || c.updCheckAt.Load() != 0 {
		t.Fatalf("fetches=%d retry=%v at=%d", u.fetches, c.updRetry.Load(), c.updCheckAt.Load())
	}
	unlock, err := c.lockOp()
	if err != nil {
		t.Fatalf("lockOp должен быть свободен: %v", err)
	}
	unlock()
	c.checkUpdateAvailable(context.Background(), false) // событие: повтор без окна
	if u.fetches != 2 {
		t.Fatalf("повтор по событию не пошёл: fetches=%d", u.fetches)
	}
}

type upToDateUpd struct {
	api.Updater
	n int
}

func (u *upToDateUpd) Check(ctx context.Context) (*api.Release, error) {
	u.n++
	return &api.Release{Version: "3.0.1", Build: 1}, nil
}

// Успешная проверка «новее нет» — окно действует; неудачная проверка окна не тратит.
func TestUpdateGapOnlyAfterSuccess(t *testing.T) {
	u := &upToDateUpd{}
	c := newUpdCore(t, u)
	c.checkUpdateAvailable(context.Background(), false)
	c.checkUpdateAvailable(context.Background(), false)
	if u.n != 1 || c.updRetry.Load() {
		t.Fatalf("окно после успешной проверки: n=%d retry=%v", u.n, c.updRetry.Load())
	}
	c.updRetry.Store(true) // как после неудачи
	c.checkUpdateAvailable(context.Background(), false)
	if u.n != 2 || c.updRetry.Load() {
		t.Fatalf("при флаге повтора окно не действует, после успеха флаг снят: n=%d", u.n)
	}
}
