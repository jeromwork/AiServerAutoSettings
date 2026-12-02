package disk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const markerName = ".ra-server"

var unsafeNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Resolve выбирает каталог состояния и папку Диска для сервера sid (api.ServerID конфига) и имени конфига.
// Вызывается один раз на событии (старт Диска после apply/channel up), без таймеров.
//   - <home> свободен, или принадлежит этому sid, или это Диск старой Программы того же сервера
//     (в server.json порт совпадает с входом sync канала) — Диск живёт в <home>; sid дописывается;
//   - иначе (чужой sid либо сомнительно) — в <home>/servers/<sid>, старое не трогается, папка Проводника — base-<имя>.
//
// Чужой маркер .ra-server в папке Проводника не перехватывается: к имени добавляется -<sid>.
func Resolve(c Config, programHome, sid, name string, channel json.RawMessage) Config {
	if sid == "" {
		return c
	}
	c.SID = sid
	root := c.Home
	if root == "" {
		root = DefaultHome(programHome)
	}
	own := rootOwned(root, sid, channel)
	if !own {
		c.Home = filepath.Join(root, "servers", sid)
	}
	base := baseDir(c.Base)
	if !own {
		n := unsafeNameRe.ReplaceAllString(strings.TrimSpace(name), "_")
		if n == "" || n == "." || n == ".." {
			n = sid
		}
		base += "-" + n
	}
	if m := readMarker(base); m != "" && m != sid {
		base += "-" + sid
	}
	if own && c.Base == "" && base == baseDir("") {
		// по умолчанию оставляем пустым, как раньше
	} else {
		c.Base = base
	}
	return c
}

// rootOwned: принадлежит ли каталог home серверу sid.
func rootOwned(home, sid string, channel json.RawMessage) bool {
	sj := readJSON(filepath.Join(home, "server.json"))
	jj := readJSON(filepath.Join(home, "join.json"))
	for _, m := range []map[string]any{sj, jj} {
		if s, _ := m["sid"].(string); s != "" {
			return s == sid
		}
	}
	if sj == nil && jj == nil {
		_, err := os.Stat(filepath.Join(home, "state", "config.xml"))
		if err != nil {
			return true // Диска нет совсем: новый, принадлежит этому серверу
		}
		return false // Диск старой Программы без server.json: чей он — неизвестно
	}
	// Состояние без sid: старый сервер. Присваиваем, только если серверный порт совпадает с входом sync канала.
	p := port(sj["listen"])
	if p == 0 {
		p = port(sj["syncPort"])
	}
	if p != 0 && p == channelSyncPort(channel) {
		stampSID(home, sid)
		return true
	}
	return false
}

func channelSyncPort(channel json.RawMessage) int {
	var ch struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if len(channel) == 0 || json.Unmarshal(channel, &ch) != nil {
		return 0
	}
	for _, in := range ch.Inbounds {
		if in["tag"] == "sync" {
			return port(in["override_port"])
		}
	}
	return 0
}

// stampSID дописывает sid в server.json/join.json (если файл есть), сохраняя остальные поля.
func stampSID(home, sid string) {
	for _, n := range []string{"server.json", "join.json"} {
		p := filepath.Join(home, n)
		m := readJSON(p)
		if m == nil {
			continue
		}
		m["sid"] = sid
		if b, err := json.Marshal(m); err == nil {
			_ = writeAtomic(p, b)
		}
	}
}

func readMarker(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, markerName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ClaimFolder создаёт папку Диска и пишет маркер .ra-server (если его ещё нет).
func ClaimFolder(dir, sid string) error {
	if sid == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if readMarker(dir) != "" {
		return nil
	}
	return os.WriteFile(filepath.Join(dir, markerName), []byte(sid), 0o644)
}
