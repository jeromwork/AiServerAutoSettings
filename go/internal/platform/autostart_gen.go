package platform

import (
	"fmt"
	"strings"
	"unicode/utf16"
)

// Чистые генераторы текстов автозапуска (без обращения к ОС) — проверяются тестами на любой платформе.
// Режим автозапуска — `supervise --home <home> --reset`: сторож поднимает ядро и трей, браузер НЕ открывает
// (страницу открывает только `launch` — двойной щелчок/ярлык), `--reset` снимает «остановлен» после прошлого сбоя.

func autostartArgs(home string) []string {
	args := []string{"supervise"}
	if home != "" {
		args = append(args, "--home", home)
	}
	return append(args, "--reset")
}

func escapeXML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;").Replace(s)
}

// winEscapeArg — как syscall.EscapeArg: аргумент командной строки Windows.
func winEscapeArg(s string) string {
	if s == "" {
		return "\"\""
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	bs := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			bs++
		case '"':
			b.WriteString(strings.Repeat("\\", bs*2+1))
			b.WriteByte(c)
			bs = 0
		default:
			b.WriteString(strings.Repeat("\\", bs))
			b.WriteByte(c)
			bs = 0
		}
	}
	b.WriteString(strings.Repeat("\\", bs*2))
	b.WriteByte('"')
	return b.String()
}

// WindowsTaskXML — задача Планировщика: при входе пользователя user, наивысшие права (HighestAvailable —
// без запроса UAC при автозапуске), в интерактивном сеансе (нужен трей), один экземпляр, без лимита времени.
func WindowsTaskXML(bin, home, user string) string {
	var parts []string
	for _, a := range autostartArgs(home) {
		parts = append(parts, winEscapeArg(a))
	}
	userTrig, userPrin := "", ""
	if user != "" {
		userTrig = "<UserId>" + escapeXML(user) + "</UserId>"
		userPrin = "<UserId>" + escapeXML(user) + "</UserId>"
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>RemoteAgents3 Autostart</Description></RegistrationInfo>
  <Triggers><LogonTrigger><Enabled>true</Enabled>%s</LogonTrigger></Triggers>
  <Principals><Principal id="Author">%s<LogonType>InteractiveToken</LogonType><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries><StopIfGoingOnBatteries>false</StopIfGoingOnBatteries><AllowHardTerminate>true</AllowHardTerminate><StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable><IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand><Enabled>true</Enabled><Hidden>false</Hidden><RunOnlyIfIdle>false</RunOnlyIfIdle><WakeToRun>false</WakeToRun><ExecutionTimeLimit>PT0S</ExecutionTimeLimit><Priority>7</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>3</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author"><Exec><Command>%s</Command><Arguments>%s</Arguments></Exec></Actions>
</Task>`, userTrig, userPrin, escapeXML(bin), escapeXML(strings.Join(parts, " ")))
}

// WindowsTaskMatches — реальная задача (вывод schtasks /Query /XML) годится: питание не мешает, без лимита времени,
// запускает именно нас в режиме supervise, при входе. Иначе задачу заменяют.
func WindowsTaskMatches(xml, bin string) bool {
	x := strings.NewReplacer("\x00", "", "\ufeff", "", " ", "", "\t", "", "\r", "", "\n", "").Replace(xml)
	need := []string{"<DisallowStartIfOnBatteries>false<", "<StopIfGoingOnBatteries>false<", "<ExecutionTimeLimit>PT0S<",
		"<LogonTrigger>", "<RunLevel>HighestAvailable<", "supervise", "--reset"}
	for _, n := range need {
		if !strings.Contains(x, n) {
			return false
		}
	}
	if b := strings.ReplaceAll(escapeXML(bin), " ", ""); b != "" && !strings.Contains(strings.ToLower(x), strings.ToLower(b)) {
		return false
	}
	return true
}

// systemd раскрывает спецификаторы и переменные даже в кавычках.
func quoteSystemd(s string) string {
	s = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "%", "%%", "$", "$$", "\n", "\\n", "\r", "\\r", "\t", "\\t").Replace(s)
	return "\"" + s + "\""
}

// SystemdUnit — system unit (root: нужен для TUN): после сети, перезапуск при сбое, без открытия страницы.
func SystemdUnit(bin, home string) string {
	var parts []string
	for _, a := range autostartArgs(home) {
		parts = append(parts, quoteSystemd(a))
	}
	execStart := quoteSystemd(bin) + " " + strings.Join(parts, " ")
	return "[Unit]\nDescription=RemoteAgents3 Service\nWants=network-online.target\nAfter=network-online.target\n\n" +
		"[Service]\nType=simple\nExecStart=" + execStart + "\nRestart=on-failure\nRestartSec=5\n\n" +
		"[Install]\nWantedBy=multi-user.target\n"
}

// LaunchdPlist — LaunchDaemon (root): запуск при загрузке, перезапуск только после сбоя.
func LaunchdPlist(label, bin, home string) string {
	argsXML := "\t\t<string>" + escapeXML(bin) + "</string>\n"
	for _, a := range autostartArgs(home) {
		argsXML += "\t\t<string>" + escapeXML(a) + "</string>\n"
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array>
%s</array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
</dict>
</plist>`, escapeXML(label), argsXML)
}

// EncodeUTF16LE — UTF-16LE с BOM: только так schtasks /XML принимает файл надёжно (в т.ч. с кириллицей в путях).
func EncodeUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, 2+2*len(u))
	out = append(out, 0xFF, 0xFE)
	for _, c := range u {
		out = append(out, byte(c), byte(c>>8))
	}
	return out
}
