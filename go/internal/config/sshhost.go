package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"remoteagents/internal/api"
)

const sshIncludeName = "remoteagents.conf"

// WriteSSHHost кладёт всё, что нужно VS Code Remote-SSH (и обычному ssh) для serverSsh: ключ ПК и known_hosts в
// <home>/ssh/<alias>/ (0600, каталог закрыт), блок «Host <alias>» в <userHome>/.ssh/remoteagents.conf и строку
// «Include remoteagents.conf» первой в <userHome>/.ssh/config. Идемпотентно; чужие записи ssh config не меняются.
// Возвращает true, если что-то записано. Нет serverSsh/сервера — ничего не делает.
func WriteSSHHost(home, userHome string, c *api.Config) (bool, error) {
	if c == nil || c.ServerSsh == nil || len(c.Servers) == 0 || userHome == "" {
		return false, nil
	}
	ss, srv := c.ServerSsh, c.Servers[0]
	dir := filepath.Join(home, "ssh", ss.Alias)
	if err := mkPrivateDir(filepath.Join(home, "ssh")); err != nil {
		return false, err
	}
	if err := mkPrivateDir(dir); err != nil {
		return false, err
	}
	key := strings.ReplaceAll(string(srv.Key), "\r\n", "\n")
	if !strings.HasSuffix(key, "\n") {
		key += "\n"
	}
	keyPath, khPath := filepath.Join(dir, "id_key"), filepath.Join(dir, "known_hosts")
	changed := false
	put := func(path string, data []byte, mode os.FileMode) error {
		if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
			return nil
		}
		changed = true
		return writeFile(path, data, mode)
	}
	if err := put(keyPath, []byte(key), 0o600); err != nil {
		return changed, err
	}
	if err := put(khPath, []byte(ss.Alias+" "+srv.HostKey+"\n"), 0o600); err != nil {
		return changed, err
	}
	sshDir := filepath.Join(userHome, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return changed, err
	}
	fwd := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }
	block := fmt.Sprintf("# Управляется RemoteAgents: файл перезаписывается при запуске программы.\nHost %s\n  HostName 127.0.0.1\n  Port %d\n  User %s\n  IdentityFile \"%s\"\n  IdentitiesOnly yes\n  HostKeyAlias %s\n  UserKnownHostsFile \"%s\"\n  StrictHostKeyChecking yes\n  ServerAliveInterval 30\n",
		ss.Alias, ss.Port, ss.User, fwd(keyPath), ss.Alias, fwd(khPath))
	if err := put(filepath.Join(sshDir, sshIncludeName), []byte(block), 0o600); err != nil {
		return changed, err
	}
	cfgPath := filepath.Join(sshDir, "config")
	old, err := os.ReadFile(cfgPath)
	if err != nil && !os.IsNotExist(err) {
		return changed, err
	}
	line := "Include " + sshIncludeName
	if !hasIncludeFirst(string(old), line) {
		// Include обязан стоять до первого Host/Match, иначе OpenSSH применит его только к тому блоку.
		if err := put(cfgPath, []byte(line+"\n"+removeLine(string(old), line)), 0o600); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

func hasIncludeFirst(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		return t == line
	}
	return false
}

func removeLine(text, line string) string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != line {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
