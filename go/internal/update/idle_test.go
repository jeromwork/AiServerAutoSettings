package update

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"remoteagents/internal/api"
)

// Источник отдал заголовки и часть байтов, потом «повис»: чтение обрывается по простою, а не висит.
func TestIdleBodyAbortsStalledDownload(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("abc"))
		w.(http.Flusher).Flush()
		<-stop
	}))
	defer srv.Close()
	defer close(stop)
	up, _ := New(api.NewPaths(t.TempDir()), nil, Options{Repo: "o/r", BaseURL: srv.URL, IdleTimeout: 200 * time.Millisecond})
	u := up.(*updater)
	start := time.Now()
	resp, err := u.getVia(context.Background(), &source{name: srcGitHub, client: u.client}, srv.URL+"/f", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, err = io.ReadAll(resp.Body)
	if err == nil || !strings.Contains(err.Error(), "нет данных") {
		t.Fatalf("want idle error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("too slow")
	}
}

// Медленный, но идущий поток (байты чаще дедлайна простоя) не обрывается.
func TestIdleBodyAllowsSlowProgress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		for i := 0; i < 6; i++ {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(80 * time.Millisecond)
		}
	}))
	defer srv.Close()
	up, _ := New(api.NewPaths(t.TempDir()), nil, Options{Repo: "o/r", BaseURL: srv.URL, IdleTimeout: 250 * time.Millisecond})
	u := up.(*updater)
	resp, err := u.getVia(context.Background(), &source{name: srcGitHub, client: u.client}, srv.URL+"/f", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil || len(b) != 6 {
		t.Fatalf("slow stream must finish: %d %v", len(b), err)
	}
}
