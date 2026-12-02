package api

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// ServerID — короткий стабильный идентификатор сервера (12 hex): sha256(lower(Host)":"Port"\n"HostKey).
// Ключ состояния «по серверу» (пробросы, Диск): смена сервера не стирает состояние прежнего.
func ServerID(s Server) string {
	sum := sha256.Sum256([]byte(strings.ToLower(s.Host) + ":" + strconv.Itoa(s.Port) + "\n" + s.HostKey))
	return hex.EncodeToString(sum[:])[:12]
}

// ServerIDOf — идентификатор основного сервера конфига (Servers[0], его использует канал); пусто, если серверов нет.
func ServerIDOf(c *Config) string {
	if c == nil || len(c.Servers) == 0 {
		return ""
	}
	return ServerID(c.Servers[0])
}
