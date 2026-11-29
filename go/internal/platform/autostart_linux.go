//go:build linux

package platform

import (
	"fmt"
	"path/filepath"

	"remoteagents/internal/api"
)

// Autostart возвращает спецификацию автозапуска через systemd unit (service_systemd_linux.go).
func (p *stubPlatform) Autostart(binPath, home, inst8 string) api.AutostartSpec {
	unitName := "remoteagents3.service"
	if inst8 != "" {
		unitName = fmt.Sprintf("remoteagents3-%s.service", inst8)
	}
	unitPath := filepath.Join("/etc/systemd/system", unitName)
	content := SystemdUnit(binPath, home)
	return api.AutostartSpec{
		Kind:    "systemd",
		Path:    unitPath,
		Content: content,
		Reload:  []string{"systemctl", "daemon-reload"},
		Install: []string{"systemctl", "enable", unitName},
		Remove:  []string{"systemctl", "disable", "--now", unitName},
		Enable:  []string{"systemctl", "enable", unitName},
		Disable: []string{"systemctl", "disable", unitName},
	}
}
