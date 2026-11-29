package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

func safeCore(t *testing.T, version string) *core {
	t.Helper()
	dir := t.TempDir()
	p := api.NewPaths(dir)
	for _, d := range []string{p.State, p.Versions, p.Tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c := &core{p: p, log: &fake.Logger{}, f: Flags{Version: version}, quit: make(chan quitReq, 1), gen: "g1",
		cfg: &api.Config{Servers: []api.Server{{Host: "h"}}}}
	c.ev.kick = make(chan struct{}, 1)
	return c
}

// (б) после установки без канала 120 с: прежняя версия с этим конфигом работала → откат.
func TestProbationRollsBackFreshInstallWithoutChannel(t *testing.T) {
	c := safeCore(t, "3.0.2")
	c.freshFrom = "3.0.1"
	st := `{"schema":1,"current":"3.0.2","lastGood":"3.0.1","prevGood":""}`
	_ = os.WriteFile(filepath.Join(c.p.Versions, "state.json"), []byte(st), 0o600)
	_ = os.MkdirAll(filepath.Join(c.p.Versions, "3.0.1"), 0o700)
	exe := "remoteagents"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	_ = os.WriteFile(filepath.Join(c.p.Versions, "3.0.1", exe), []byte("x"), 0o700)
	b, _ := json.Marshal(chanOK{Version: "3.0.1", Gen: "g1"})
	_ = os.WriteFile(filepath.Join(c.p.State, chanOKFile), b, 0o600)

	c.probationDecide(context.Background())
	select {
	case q := <-c.quit:
		if q.code != api.ExitRestart || q.msg["t"] != api.MsgRollback {
			t.Fatalf("ждали откат, получили %+v", q)
		}
	default:
		t.Fatal("отката нет")
	}
}

// Без истории канала откатывать нечего: версия остаётся и good уходит (сторож не должен откатить её молча).
func TestProbationKeepsWhenNothingToCompare(t *testing.T) {
	c := safeCore(t, "3.0.2")
	c.freshFrom = "3.0.1"
	c.probationDecide(context.Background())
	if len(c.quit) != 0 || !c.goodSent.Load() {
		t.Fatalf("quit=%d good=%v", len(c.quit), c.goodSent.Load())
	}
}

// (в) good не отправляется при старте, пока канал не поднялся; уходит на первом up.
func TestGoodWaitsForChannelUp(t *testing.T) {
	c := safeCore(t, "3.0.2")
	if !c.channelExpected() {
		t.Fatal("канал должен ожидаться")
	}
	if c.goodSent.Load() {
		t.Fatal("good до подъёма канала")
	}
	c.failStart(errors.New("sing-box не получен"))
	if c.goodSent.Load() {
		t.Fatal("good после сбоя старта сети при конфиге с каналом")
	}
	updates := make(chan api.ChannelState, 2)
	updates <- api.ChannelState{State: "connecting"}
	close(updates)
	c.watchChannel(context.Background(), updates, func() {})
	if c.goodSent.Load() {
		t.Fatal("good без up")
	}
	updates = make(chan api.ChannelState, 1)
	updates <- api.ChannelState{State: "up", Session: 1}
	close(updates)
	c.runCtx = context.Background()
	c.watchChannel(context.Background(), updates, func() {})
	if !c.goodSent.Load() {
		t.Fatal("good после up не отправлен")
	}
}

// Конфиг без канала: good сразу (ждать нечего).
func TestGoodImmediateWithoutChannel(t *testing.T) {
	c := safeCore(t, "3.0.2")
	c.cfg = &api.Config{}
	if c.channelExpected() {
		t.Fatal("канал не ожидается")
	}
}

type devUpd2 struct {
	api.Updater
	cand   string
	staged bool
}

func (u *devUpd2) ReceiveDev(ctx context.Context, body io.Reader, sha, ver string) (string, error) {
	return u.cand, nil
}
func (u *devUpd2) Stage(ctx context.Context, cand, ver string) error { u.staged = true; return nil }

// (г) InstallDev без sing-box: отказ ДО Stage, кандидат удалён, переключения нет.
func TestInstallDevRefusedWithoutSingbox(t *testing.T) {
	oldE, oldL := candidateEmbedsSingbox, singboxLocal
	defer func() { candidateEmbedsSingbox, singboxLocal = oldE, oldL }()
	candidateEmbedsSingbox = func(context.Context, string) bool { return false }
	singboxLocal = func(api.Paths) bool { return false }

	c := safeCore(t, "3.0.1")
	cand := filepath.Join(c.p.Tmp, "candidate-1.tmp")
	_ = os.WriteFile(cand, []byte("x"), 0o700)
	u := &devUpd2{cand: cand}
	c.upd = u
	err := c.InstallDev(context.Background(), strings.NewReader("x"), strings.Repeat("a", 64), "3.0.2")
	if err == nil || u.staged || len(c.quit) != 0 {
		t.Fatalf("err=%v staged=%v quit=%d", err, u.staged, len(c.quit))
	}
	if _, e := os.Stat(cand); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("кандидат не удалён")
	}
	if _, e := os.Stat(filepath.Join(c.p.State, updatingFile)); e == nil {
		t.Fatal("метка обновления не должна ставиться при отказе")
	}

	// с локальным sing-box — ставится и запускает испытательный срок (метка updating).
	singboxLocal = func(api.Paths) bool { return true }
	_ = os.WriteFile(cand, []byte("x"), 0o700)
	if err := c.InstallDev(context.Background(), strings.NewReader("x"), strings.Repeat("a", 64), "3.0.2"); err != nil {
		t.Fatal(err)
	}
	if !u.staged || len(c.quit) != 1 {
		t.Fatalf("staged=%v quit=%d", u.staged, len(c.quit))
	}
	if _, e := os.Stat(filepath.Join(c.p.State, updatingFile)); e != nil {
		t.Fatal("InstallDev не пометил обновление (нет испытательного срока)")
	}
}
