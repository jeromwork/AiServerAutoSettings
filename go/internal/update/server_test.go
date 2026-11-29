package update

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hiddeco/sshsig"

	"remoteagents/internal/api"
)

// Фейковый ra-lab: /ra-releases/v3-latest/<файл> с Range (http.ServeContent), как серверная ручка.
type fakeServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	files    map[string][]byte
	hits     []string // "GET имя" / "GET имя range=..."
	cutOnce  string   // имя файла: первый ответ без Range оборвать на полпути
	cutDone  bool
	dials    int
	dialErr  error
	notReady bool
	binName  string
	gzName   string
	wantBin  []byte
	gzBytes  []byte
	r        *release
}

func newFakeServer(t *testing.T, r *release, mutate func(f *fakeServer)) *fakeServer {
	t.Helper()
	binName := "remoteagents-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	var zb bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&zb, gzip.BestCompression)
	_, _ = zw.Write(r.bin)
	_ = zw.Close()
	f := &fakeServer{r: r, binName: binName, gzName: binName + ".gz", wantBin: r.bin, gzBytes: zb.Bytes(), files: map[string][]byte{}}
	if mutate != nil {
		mutate(f)
	}
	f.build()
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) build() {
	ver := []byte("3.0.42\n")
	bs, gs, vs := sha256.Sum256(f.wantBin), sha256.Sum256(f.gzBytes), sha256.Sum256(ver)
	sums := fmt.Sprintf("%s  version.txt\n%s  %s\n%s  %s\n", hex.EncodeToString(vs[:]), hex.EncodeToString(bs[:]), f.binName, hex.EncodeToString(gs[:]), f.gzName)
	sg, _ := sshsig.Sign(strings.NewReader(sums), f.r.signer, sshsig.HashSHA256, "ra3-release")
	f.files["checksums.txt"] = []byte(sums)
	f.files["checksums.txt.sig"] = sshsig.Armor(sg)
	f.files["version.txt"] = ver
	f.files[f.binName] = f.wantBin
	if _, ok := f.files[f.gzName]; !ok {
		f.files[f.gzName] = f.gzBytes
	}
}

func (f *fakeServer) handle(w http.ResponseWriter, q *http.Request) {
	name := strings.TrimPrefix(q.URL.Path, "/ra-releases/v3-latest/")
	f.mu.Lock()
	body, ok := f.files[name]
	rg := q.Header.Get("Range")
	f.hits = append(f.hits, "GET "+name+" "+rg)
	cut := f.cutOnce == name && !f.cutDone && rg == ""
	if cut {
		f.cutDone = true
	}
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, q)
		return
	}
	if cut {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	http.ServeContent(w, q, name, time.Time{}, bytes.NewReader(body))
}

func (f *fakeServer) hit(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, h := range f.hits {
		if strings.Contains(h, substr) {
			n++
		}
	}
	return n
}

func (f *fakeServer) source() *ServerSource {
	addr := f.srv.Listener.Addr().String()
	return &ServerSource{
		Base: "http://127.0.0.1:8199/ra-releases/v3-latest",
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			f.mu.Lock()
			f.dials++
			err := f.dialErr
			f.mu.Unlock()
			if err != nil {
				return nil, err
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		Ready: func() bool { f.mu.Lock(); defer f.mu.Unlock(); return !f.notReady },
	}
}

func serverUpdater(t *testing.T, r *release, f *fakeServer) (api.Updater, api.Paths) {
	t.Helper()
	p := api.NewPaths(t.TempDir())
	for _, d := range []string{p.Tmp, p.Versions, p.Config} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	u, err := New(p, nil, Options{Repo: "o/r", Signers: []string{r.signers}, BaseURL: r.srv.URL, Server: f.source()})
	if err != nil {
		t.Fatal(err)
	}
	return u, p
}

func checkFetch(t *testing.T, u api.Updater, p api.Paths, want []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rel, err := u.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cand, err := u.Fetch(ctx, *rel)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(cand)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("candidate differs: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(p.Tmp, "update-*.part")); len(left) != 0 {
		t.Fatalf("partial file left: %v", left)
	}
}

func TestServerFirstGzipThenVerified(t *testing.T) {
	r := newRelease(t)
	f := newFakeServer(t, r, nil)
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
	if f.hit(f.gzName) == 0 || f.hit("GET "+f.binName+" ") != 0 {
		t.Fatalf("want compressed file from server only, hits=%v", f.hits)
	}
	if len(r.bin) <= len(f.gzBytes) {
		t.Fatal("gzip did not shrink the test binary")
	}
}

func TestServerDownFallsBackToGitHub(t *testing.T) {
	r := newRelease(t)
	f := newFakeServer(t, r, func(f *fakeServer) { f.dialErr = errors.New("channel: not-up") })
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
	if f.hit("GET") != 0 {
		t.Fatal("server must not be reached")
	}
}

func TestServerNotReadySkipped(t *testing.T) {
	r := newRelease(t)
	f := newFakeServer(t, r, func(f *fakeServer) { f.notReady = true })
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
	f.mu.Lock()
	d := f.dials
	f.mu.Unlock()
	if d != 0 {
		t.Fatalf("channel not up: server must not be dialed, dials=%d", d)
	}
}

func TestServerBadSignatureFallsBackToGitHub(t *testing.T) {
	r := newRelease(t)
	f := newFakeServer(t, r, func(f *fakeServer) {})
	sig := append([]byte(nil), f.files["checksums.txt.sig"]...)
	sig[len(sig)/2] ^= 1
	f.files["checksums.txt.sig"] = sig
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
	if f.hit(f.gzName) != 0 {
		t.Fatal("nothing must be downloaded from a server with a bad signature")
	}
}

func TestServerCorruptGzipFallsBackToGitHub(t *testing.T) {
	r := newRelease(t)
	f := newFakeServer(t, r, func(f *fakeServer) {
		bad := append([]byte(nil), f.gzBytes...)
		f.files[f.gzName] = bad // сумма в подписанном списке — от исходного файла
		bad[len(bad)/2] ^= 1
	})
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
}

func TestServerGzipWithWrongContentInsideIsRefused(t *testing.T) {
	// Сжатый файл цел (SHA сжатого сходится), но внутри не тот exe: SHA exe не сойдётся, берём GitHub.
	r := newRelease(t)
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	_, _ = zw.Write([]byte("not the binary"))
	_ = zw.Close()
	f := newFakeServer(t, r, func(f *fakeServer) { f.gzBytes = zb.Bytes() })
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
}

func TestInterruptedDownloadResumesWithRange(t *testing.T) {
	r := newRelease(t)
	f := newFakeServer(t, r, func(f *fakeServer) { f.cutOnce = f.gzName })
	u, p := serverUpdater(t, r, f)
	checkFetch(t, u, p, r.bin)
	f.mu.Lock()
	defer f.mu.Unlock()
	resumed := false
	for _, h := range f.hits {
		if strings.Contains(h, f.gzName+" bytes=") {
			resumed = true
		}
	}
	if !resumed {
		t.Fatalf("want Range request after the cut, hits=%v", f.hits)
	}
}

func TestServerHTMLIsUnavailableNotError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html>page</html>"))
	}))
	defer srv.Close()
	u := &updater{o: Options{Server: &ServerSource{Base: srv.URL}}}
	src := &source{name: srcServer, client: srv.Client()}
	_, err := u.getVia(context.Background(), src, srv.URL+"/x", 0)
	if !errors.Is(err, errSourceUnavailable) {
		t.Fatalf("err = %v", err)
	}
}
