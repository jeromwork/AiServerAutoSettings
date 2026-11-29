//go:build darwin

package platform

import (
	"fmt"
	"path/filepath"

	"remoteagents/internal/api"
)

// Autostart возвращает спецификацию автозапуска через launchd plist (service_darwin.go).
func (p *stubPlatform) Autostart(binPath, home, inst8 string) api.AutostartSpec {
	label := "com.remoteagents3"
	if inst8 != "" {
		label = fmt.Sprintf("com.remoteagents3.%s", inst8)
	}
	plistPath := filepath.Join("/Library/LaunchDaemons", label+".plist")
	plistContent := LaunchdPlist(label, binPath, home)
	return api.AutostartSpec{
		Kind:    "launchd",
		Path:    plistPath,
		Content: plistContent,
		Install: []string{"launchctl", "enable", "system/" + label}, // не load: RunAtLoad запустил бы второй экземпляр сразу; демон подхватится при загрузке
		Remove:  []string{"launchctl", "unload", "-w", plistPath},
		Enable:  []string{"launchctl", "enable", "system/" + label},
		Disable: []string{"launchctl", "disable", "system/" + label},
	}
}
