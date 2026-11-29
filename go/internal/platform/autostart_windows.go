//go:build windows

package platform

import (
	"fmt"
	osuser "os/user"
	"path/filepath"

	"remoteagents/internal/api"
)

// Autostart возвращает спецификацию автозапуска через schtasks (autostart.py 30–33).
func (p *stubPlatform) Autostart(binPath, home, inst8 string) api.AutostartSpec {
	if len(inst8) > 6 {
		inst8 = inst8[:6]
	}
	taskName := "RemoteAgents3"
	if inst8 != "" {
		taskName = fmt.Sprintf("RemoteAgents3-%s", inst8)
	}
	xmlDir := home
	if xmlDir == "" {
		xmlDir = filepath.Dir(binPath)
	}
	xmlPath := filepath.Join(xmlDir, taskName+".xml")
	user := ""
	if u, err := osuser.Current(); err == nil {
		user = u.Username
	}
	xmlContent := WindowsTaskXML(binPath, home, user)
	var stale [][]string
	if taskName != "RemoteAgents3" { // прежняя задача без суффикса (вручную/старым установщиком) мешает: два автозапуска и чужие настройки
		stale = [][]string{{"schtasks", "/Delete", "/TN", "RemoteAgents3", "/F"}}
	}
	return api.AutostartSpec{
		Kind:    "schtasks",
		Path:    xmlPath,
		Content: xmlContent,
		Query:   []string{"schtasks", "/Query", "/TN", taskName},
		Install: []string{"schtasks", "/Create", "/TN", taskName, "/XML", xmlPath, "/F"},
		Remove:  []string{"schtasks", "/Delete", "/TN", taskName, "/F"},
		Enable:  []string{"schtasks", "/Change", "/TN", taskName, "/ENABLE"},
		Disable: []string{"schtasks", "/Change", "/TN", taskName, "/DISABLE"},
		Export:  []string{"schtasks", "/Query", "/TN", taskName, "/XML"},
		Matches: func(x string) bool { return WindowsTaskMatches(x, binPath) },
		Stale:   stale,
	}
}
