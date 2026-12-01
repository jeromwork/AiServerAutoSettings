package core

import (
	"os"

	"remoteagents/internal/api"
	"remoteagents/internal/config"
)

// writeSSHHost — serverSsh из конфига → ключ и запись «Host <alias>» в ~/.ssh (для VS Code Remote-SSH). Сбой не мешает запуску.
func (c *core) writeSSHHost(log api.Logger) {
	if c.cfg == nil || c.cfg.ServerSsh == nil {
		return
	}
	uh, err := os.UserHomeDir()
	if err != nil {
		log.Warn("core: ssh-host", "err", err.Error())
		return
	}
	if changed, err := config.WriteSSHHost(c.p.Home, uh, c.cfg); err != nil {
		log.Warn("core: ssh-host", "err", err.Error())
	} else if changed {
		log.Info("core: ssh-host", "alias", c.cfg.ServerSsh.Alias, "port", c.cfg.ServerSsh.Port)
	}
}
