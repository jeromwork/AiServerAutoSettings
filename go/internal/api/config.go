package api

import (
	"encoding/json"
	"strings"
)

// Config — нормализованная модель remoteagents-2. Отображение JSON → модель — блок C, таблица C2.
type Config struct {
	Format    string
	Name      string
	Servers   []Server
	Paths     PathsCfg
	VPN       VPNCfg
	LAN       []LANCfg
	Tun       TunCfg
	Happier   HappierCfg
	Forwards  []ForwardCfg
	ServerSsh *ServerSshCfg // serverSsh: запись ssh config для VS Code Remote-SSH через forward на sshd сервера
	LanProxy  *LanProxyCfg
	Control   ControlCfg
	Autostart bool
	Update    UpdateCfg
	Disk      json.RawMessage
	Raw       json.RawMessage
	Unknown   []string
}

// ServerSshCfg — serverSsh {alias, port, user}: Host <alias> → 127.0.0.1:<port> (forward до sshd сервера), ключ ПК из server.key.
type ServerSshCfg struct {
	Alias string
	Port  int
	User  string
}

type Server struct {
	Host    string
	Port    int
	User    string
	HostKey string
	Key     []byte
}

// EntryRef — элемент paths.entries: строка "имя" или объект; все поля объекта сохраняются.
type EntryRef struct {
	Name    string
	Enabled bool     // нет поля → true; false → путь не строится (paths.py 202–215)
	Kinds   []string // нет поля → все KINDS v2: hy2,hy2obfs,tuic,trojan,reality,shadowtls,ws-direct,ws-cdn
	Extra   map[string]json.RawMessage
}

type PathsCfg struct {
	Entries   []EntryRef
	Relays    []map[string]any // элементы v2 как есть; enabled:false → пропуск (paths.py 202–215)
	Hops      []map[string]any
	CDN       []map[string]any
	WSEntries []map[string]any
	Secrets   map[string]json.RawMessage // имя узла → расшифрованный JSON
	Channel   json.RawMessage            // расшифрованный JSON канала; nil если нет
}

type VPNCfg struct {
	Mode    string // off | auto | only
	Bridges []string
	Direct  VPNDirect
	// ExitIPs — ожидаемые внешние адреса выхода (vpn.exitIPs); пусто → IP узлов vpn.nodes.
	ExitIPs []string
	// LockExit — галочка «выход только через наш адрес» (vpn.lockExit): strict_route, прямые исключения РФ/доменов остаются, при сбое — перекрытие, а не fail-open.
	LockExit bool
	// DNSViaServer — галочка «DNS через наш сервер» (vpn.dnsViaServer): sing-box VPN сам отвечает на DNS из TUN (hijack-dns) и спрашивает 8.8.8.8 по DoH через vpn-out. Не зависит от LockExit.
	DNSViaServer bool
	// Nodes — собственные узлы VPN (vpn.nodes): имя → расшифрованный outbound sing-box (JSON с полем type). Работают без paths/server.
	Nodes map[string]json.RawMessage
}

// HasChannel — в конфиге есть сервер каналов. Нет — режим «только VPN»: канал, ЛВС, Диск и forward не запускаются.
func (c *Config) HasChannel() bool { return c != nil && len(c.Servers) > 0 }

type VPNDirect struct {
	Domains []string        // нет поля → RU_DOMAINS v2 (vpn.py 29–31)
	GeoIP   json.RawMessage // как v2 _geoip_cfg
	// Lists — списки адресов «напрямую», поставляемые конфигом (vpn.direct.geoip = {"lists":[...]}); пусто — вшитый ru.
	Lists []GeoIPList
}

// GeoIPList — один список адресов (sing-box rule-set binary): State/geoip-<Name>.srs, проверка по SHA256.
type GeoIPList struct {
	Name   string // [a-z0-9-]
	SHA256 string // 64 hex, нижний регистр
	URL    string // запасной абсолютный URL (http/https)
	Path   string // путь на нашем сервере относительно 127.0.0.1:8199 (через канал), например ra-releases/<тег>/geoip-ru.srs
}

type LANCfg struct {
	Name, Host, TestHost string
	Port, TestPort       int
	TestHostKeys         []string // отпечатки SSH-ключа testHost (SHA256:<base64>)
	Share                LANShare
}
type LANShare struct {
	Enabled bool // нет поля share или enabled → true (forward.py 45–47)
	Subnets []string
	Domains []string
}

type TunCfg struct {
	Enabled bool
	Address string
}
type HappierCfg struct {
	LocalWeb  *LocalWeb
	KeySecret string // имя секрета (paths.secrets) с ключом аккаунта Happier; сам ключ в модель не копируется
}
type LocalWeb struct {
	Enabled          bool
	Port, ServerPort int
}

// ForwardCfg — нормализовано: Listen — только порт (1..65535); формы JSON: число или строка из цифр (как int(f['listen']) v2).
// Строка "адрес:порт" — отказ semantic "forwards.listen" (v3 слушает только 127.0.0.1).
type ForwardCfg struct {
	Listen int
	ToHost string
	ToPort int
}
type LanProxyCfg struct{ Port int }

// ControlCfg: JSON "control" (bool, нет → true) + v3-поле верхнего уровня "controlRunAs" (строка, нет → "").
type ControlCfg struct {
	Enabled bool
	RunAs   string
}
type UpdateCfg struct {
	Auto    bool   // JSON update.auto, нет → true
	Channel string // JSON update.channel, нет → "v3-latest"
}

// IsRelayPath — путь через relay-узел sparfum (77.91.72.183): запасной, прямые/ws-/через-чужой-VPN пути предпочтительнее.
func IsRelayPath(name string) bool {
	return strings.Contains(name, "sparfum") || strings.Contains(name, "-relay-") || strings.HasPrefix(name, "relay-")
}
