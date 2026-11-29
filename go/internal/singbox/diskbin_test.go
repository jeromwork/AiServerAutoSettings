package singbox

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"remoteagents/internal/api"
)

func TestDiskAssetPerPlatform(t *testing.T) {
	for _, c := range []struct{ os, arch, suffix string }{
		{"windows", "amd64", ".exe.zip"}, {"linux", "amd64", ".tar.gz"}, {"linux", "arm64", ".tar.gz"},
		{"darwin", "amd64", ".zip"}, {"darwin", "arm64", ".zip"},
	} {
		a, err := selectDiskAsset(c.os, c.arch)
		if err != nil {
			t.Fatalf("%s/%s: %v", c.os, c.arch, err)
		}
		if !strings.HasSuffix(a.URL, c.suffix) || len(a.SHA256) != 64 || len(a.BinSHA256) != 64 {
			t.Fatalf("%s/%s: %+v", c.os, c.arch, a)
		}
		if c.os != "windows" && (!strings.HasSuffix(a.BinPath, "/syncthing") || !strings.Contains(a.URL, "syncthing/syncthing")) {
			t.Fatalf("%s/%s: %+v", c.os, c.arch, a)
		}
	}
	if _, err := selectDiskAsset("freebsd", "amd64"); err == nil {
		t.Fatal("freebsd должен быть без сборки")
	}
	if DiskBinArgs("windows")[0] != "syncthing" || DiskBinArgs("linux") != nil || DiskBinArgs("darwin") != nil {
		t.Fatal("DiskBinArgs")
	}
}

func syntheticArchive(t *testing.T, zipFmt bool, entry string, body []byte) []byte {
	var buf bytes.Buffer
	if zipFmt {
		w := zip.NewWriter(&buf)
		f, _ := w.Create(entry)
		f.Write(body)
		w.Close()
		return buf.Bytes()
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: entry, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
	tw.Write(body)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestDiskUnpackSynthetic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("права POSIX")
	}
	body := []byte("#!/bin/sh\necho syncthing\n")
	bs := sha256.Sum256(body)
	for _, zipFmt := range []bool{false, true} {
		entry := "syncthing-x-v1/syncthing"
		data := syntheticArchive(t, zipFmt, entry, body)
		as := sha256.Sum256(data)
		ext := "/a.tar.gz"
		if zipFmt {
			ext = "/a.zip"
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
		home := t.TempDir()
		p := api.NewPaths(home)
		sel := asset{OS: "linux", Arch: "amd64", URL: srv.URL + ext, SHA256: hex.EncodeToString(as[:]), BinPath: entry, BinSHA256: hex.EncodeToString(bs[:])}
		dst := filepath.Join(p.Bin, "syncthing")
		if err := downloadFrom(context.Background(), p, nopTraces{}, sel, sel.URL, dst); err != nil {
			t.Fatalf("zip=%v: %v", zipFmt, err)
		}
		st, err := os.Stat(dst)
		if err != nil || st.Mode().Perm()&0o100 == 0 {
			t.Fatalf("zip=%v: нет права запуска: %v %v", zipFmt, st, err)
		}
		sel.BinSHA256 = strings.Repeat("0", 64)
		if err := downloadFrom(context.Background(), p, nopTraces{}, sel, sel.URL, dst+"2"); err == nil {
			t.Fatalf("zip=%v: неверный sha бинарника принят", zipFmt)
		}
		srv.Close()
	}
}
