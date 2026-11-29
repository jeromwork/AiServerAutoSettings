package singbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"remoteagents/internal/api"
)

// Архив sing-box с «нашего сервера через канал»: клиент с собственным Dial, проверка SHA архива и бинарника как у GitHub.
func TestDownloadFromServerClient(t *testing.T) {
	bin := []byte("fake-sing-box-binary")
	var tb bytes.Buffer
	zw := gzip.NewWriter(&tb)
	tw := tar.NewWriter(zw)
	_ = tw.WriteHeader(&tar.Header{Name: "sb/sing-box", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(bin))})
	_, _ = tw.Write(bin)
	_ = tw.Close()
	_ = zw.Close()
	as, bs := sha256.Sum256(tb.Bytes()), sha256.Sum256(bin)
	sel := asset{SHA256: hex.EncodeToString(as[:]), BinPath: "sb/sing-box", BinSHA256: hex.EncodeToString(bs[:])}

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		hits++
		if q.URL.Path != "/ra-releases/v3-latest/sb.tar.gz" {
			http.NotFound(w, q)
			return
		}
		_, _ = w.Write(tb.Bytes())
	}))
	defer srv.Close()
	dialed := 0
	cl := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, n, _ string) (net.Conn, error) {
		dialed++
		var d net.Dialer
		return d.DialContext(ctx, n, srv.Listener.Addr().String())
	}}}
	p := api.NewPaths(t.TempDir())
	dst := filepath.Join(p.Bin, "ra-core")
	if err := os.MkdirAll(p.Bin, 0o700); err != nil {
		t.Fatal(err)
	}
	tr := nopTraces{}
	if _, err := downloadFromInner(context.Background(), p, tr, sel, "http://127.0.0.1:8199/ra-releases/v3-latest/sb.tar.gz", dst, cl); err != nil {
		t.Fatal(err)
	}
	if dialed == 0 || hits != 1 {
		t.Fatalf("server client not used: dialed=%d hits=%d", dialed, hits)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, bin) {
		t.Fatal("binary content differs")
	}
	// Подмена архива на сервере: SHA архива не сойдётся → ошибка (вызывающий перейдёт на GitHub).
	sel.SHA256 = hex.EncodeToString(make([]byte, 32))
	if _, err := downloadFromInner(context.Background(), p, tr, sel, "http://127.0.0.1:8199/ra-releases/v3-latest/sb.tar.gz", dst, cl); err == nil {
		t.Fatal("tampered archive accepted")
	}
}

func TestServerSourceUnsetIsSkipped(t *testing.T) {
	SetServerSource(nil)
	if cl, _ := serverBinary(); cl != nil {
		t.Fatal("no source configured, must be nil")
	}
}

type nopTraces struct{}

func (nopTraces) Intent(api.Trace) error                                             { return nil }
func (nopTraces) Applied(string, string, map[string]string, map[string]string) error { return nil }
func (nopTraces) Done(string, string) error                                          { return nil }
func (nopTraces) Instance() string                                                   { return "00000000000000000000000000000000" }
