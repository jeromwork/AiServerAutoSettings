package platform

import (
	"strings"
	"testing"
)

func TestAutostartWindowsTaskXML(t *testing.T) {
	x := WindowsTaskXML(`C:\Users\a b\bin\remoteagents.exe`, `C:\Users\a b\RA`, `PC\a & b`)
	for _, w := range []string{
		"<LogonTrigger>", "<UserId>PC\\a &amp; b</UserId>", "<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>HighestAvailable</RunLevel>", "<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<Command>C:\\Users\\a b\\bin\\remoteagents.exe</Command>",
		`<Arguments>supervise --home &quot;C:\Users\a b\RA&quot; --reset</Arguments>`,
	} {
		if !strings.Contains(x, w) {
			t.Errorf("нет %q в XML:\n%s", w, x)
		}
	}
	if strings.Contains(WindowsTaskXML("c.exe", "h", ""), "<UserId>") {
		t.Error("UserId без пользователя")
	}
}

func TestAutostartSystemdUnit(t *testing.T) {
	u := SystemdUnit("/opt/ra/remoteagents", "/root/ra home")
	for _, w := range []string{
		"After=network-online.target", "Wants=network-online.target", "Restart=on-failure", "WantedBy=multi-user.target",
		`ExecStart="/opt/ra/remoteagents" "supervise" "--home" "/root/ra home" "--reset"`,
	} {
		if !strings.Contains(u, w) {
			t.Errorf("нет %q в unit:\n%s", w, u)
		}
	}
	if strings.Contains(u, "launch") || strings.Contains(u, "xdg-open") {
		t.Error("автозапуск не должен открывать страницу")
	}
}

func TestAutostartLaunchdPlist(t *testing.T) {
	p := LaunchdPlist("com.remoteagents3.ab", "/usr/local/ra & co/remoteagents", "/var/ra")
	for _, w := range []string{
		"<key>RunAtLoad</key><true/>", "<key>SuccessfulExit</key><false/>", "<string>com.remoteagents3.ab</string>",
		"<string>/usr/local/ra &amp; co/remoteagents</string>", "<string>supervise</string>", "<string>--reset</string>",
	} {
		if !strings.Contains(p, w) {
			t.Errorf("нет %q в plist:\n%s", w, p)
		}
	}
}

func TestWinEscapeArg(t *testing.T) {
	for in, want := range map[string]string{"a": "a", "": `""`, `a b`: `"a b"`, `a"b`: `"a\"b"`, `a b\`: `"a b\\"`} {
		if got := winEscapeArg(in); got != want {
			t.Errorf("%q: %q != %q", in, got, want)
		}
	}
}
