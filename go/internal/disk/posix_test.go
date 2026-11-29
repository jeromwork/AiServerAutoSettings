package disk

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBaseDirPOSIX(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	h, _ := os.UserHomeDir()
	if got := baseDir(""); got != filepath.Join(h, "Disk") {
		t.Fatal(got)
	}
	if got := baseDir("~/Docs/"); got != filepath.Join(h, "Docs") {
		t.Fatal(got)
	}
	if got := baseDir("/srv/disk//x/"); got != "/srv/disk/x" {
		t.Fatal(got)
	}
	if got := DefaultHome("/p"); got != "/p/disk" {
		t.Fatal(got)
	}
}
