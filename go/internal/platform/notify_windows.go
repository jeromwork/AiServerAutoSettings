//go:build windows

package platform

import (
	"os"
	"os/exec"
	"syscall"
)

// Notify — всплывающее сообщение у значка: одноразовый скрытый PowerShell с NotifyIcon (текст идёт через переменные окружения).
// Неблокирующее: своя горутина.
func Notify(title, text string) {
	go func() {
		const script = `Add-Type -AssemblyName System.Windows.Forms,System.Drawing;` +
			`$n=New-Object System.Windows.Forms.NotifyIcon;$n.Icon=[System.Drawing.SystemIcons]::Warning;$n.Visible=$true;` +
			`$n.ShowBalloonTip(10000,$env:RA_T,$env:RA_X,[System.Windows.Forms.ToolTipIcon]::Warning);` +
			`Start-Sleep -Seconds 11;$n.Dispose()`
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
		cmd.Env = append(os.Environ(), "RA_T="+title, "RA_X="+text)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		if cmd.Start() == nil {
			_ = cmd.Wait()
		}
	}()
}
