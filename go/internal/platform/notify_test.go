//go:build !windows

package platform

import "testing"

func TestAsEscape(t *testing.T) {
	if got := asEscape("a\"b\\c\nd"); got != `a\"b\\c d` {
		t.Fatalf("%q", got)
	}
}

func TestNotifyCmd(t *testing.T) {
	if n, a := notifyCmd("darwin", `T"x`, "msg"); n != "osascript" || a[1] != `display notification "msg" with title "T\"x"` {
		t.Fatalf("%s %v", n, a)
	}
	if n, _ := notifyCmd("linux", "t", "m"); n != "notify-send" {
		t.Fatal(n)
	}
}
