package geoip

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"remoteagents/internal/api"
)

func shaOf(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func srv(t *testing.T, body []byte, code int, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if code != 200 {
			http.Error(w, "no", code)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			_, _ = zw.Write(body)
			_ = zw.Close()
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestServerFirstThenFile(t *testing.T) {
	data := []byte("ru-list-v1")
	var srvHits, urlHits atomic.Int32
	ours, other := srv(t, data, 200, &srvHits), srv(t, data, 200, &urlHits)
	st := t.TempDir()
	f := &Fetcher{State: st, Server: ours.Client(), ServerBase: ours.URL}
	l := api.GeoIPList{Name: "ru", SHA256: shaOf(data), Path: "ra-releases/geoip-1/geoip-ru.srs", URL: other.URL + "/x.srs"}
	ch, err := f.Ensure(context.Background(), l)
	if err != nil || !ch {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	if b, _ := os.ReadFile(Path(st, "ru")); string(b) != string(data) || srvHits.Load() != 1 || urlHits.Load() != 0 {
		t.Fatalf("file=%q srv=%d url=%d", b, srvHits.Load(), urlHits.Load())
	}
	// sha совпал — без обращений к источникам
	ch, err = f.Ensure(context.Background(), l)
	if err != nil || ch || srvHits.Load() != 1 || urlHits.Load() != 0 {
		t.Fatalf("second: ch=%v err=%v srv=%d", ch, err, srvHits.Load())
	}
}

func TestServerDownFallsBackToURL(t *testing.T) {
	data := []byte("ru-list-v2")
	var srvHits, urlHits atomic.Int32
	ours, other := srv(t, nil, 500, &srvHits), srv(t, data, 200, &urlHits)
	st := t.TempDir()
	f := &Fetcher{State: st, Server: ours.Client(), ServerBase: ours.URL}
	ch, err := f.Ensure(context.Background(), api.GeoIPList{Name: "ru", SHA256: shaOf(data), Path: "ra-releases/x/geoip-ru.srs", URL: other.URL + "/x.srs"})
	if err != nil || !ch || srvHits.Load() != 1 || urlHits.Load() != 1 {
		t.Fatalf("ch=%v err=%v srv=%d url=%d", ch, err, srvHits.Load(), urlHits.Load())
	}
	// канал не up (Server == nil): сразу url
	st2 := t.TempDir()
	f2 := &Fetcher{State: st2}
	if ch, err = f2.Ensure(context.Background(), api.GeoIPList{Name: "ru", SHA256: shaOf(data), Path: "p", URL: other.URL}); err != nil || !ch {
		t.Fatalf("no channel: %v %v", ch, err)
	}
}

func TestWrongSHARefusedKeepsOldFile(t *testing.T) {
	var hits atomic.Int32
	bad := srv(t, []byte("tampered"), 200, &hits)
	st := t.TempDir()
	_ = os.WriteFile(Path(st, "ru"), []byte("old"), 0o644)
	f := &Fetcher{State: st, Server: bad.Client(), ServerBase: bad.URL}
	ch, err := f.Ensure(context.Background(), api.GeoIPList{Name: "ru", SHA256: shaOf([]byte("expected")), Path: "p", URL: bad.URL})
	if err == nil || ch || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	if b, _ := os.ReadFile(Path(st, "ru")); string(b) != "old" {
		t.Fatalf("old file replaced: %q", b)
	}
	if _, e := os.Stat(Path(st, "ru") + ".tmp"); e == nil {
		t.Fatal("tmp left")
	}
}

func TestNoSourceAndHTMLRefused(t *testing.T) {
	f := &Fetcher{State: t.TempDir()}
	if _, err := f.Ensure(context.Background(), api.GeoIPList{Name: "ru", SHA256: strings.Repeat("0", 64), Path: "p"}); err == nil {
		t.Fatal("expected error without sources")
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>"))
	}))
	defer page.Close()
	if _, err := f.Ensure(context.Background(), api.GeoIPList{Name: "ru", SHA256: shaOf([]byte("<html>")), URL: page.URL}); err == nil {
		t.Fatal("html page accepted")
	}
}
