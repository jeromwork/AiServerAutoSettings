package api

import "context"

// Effective — желаемое состояние частей ВСЕГДА целиком (нельзя выключить VPN, случайно сбросив LAN).
type Effective struct {
	VPN bool
	LAN bool
}

// RenderContext — всё, что нужно генератору. Заполняет singbox.New/Apply, части только читают.
type RenderContext struct {
	Cfg           *Config
	Mode          Mode
	Instance      string // 32 hex; адаптеры: "ra3-"+Instance[:8]+"-vpn" / "-lan"
	ChanPort      int
	PathPort      func(name string) int // локальный порт входа, ведущего прямо в путь name (0 — входы по путям не нужны/нет порта)
	ClashPort     int
	OnPaths       func(miss map[string]string) // render канала: пропущенные пути (имя → причина); вызывается при каждой сборке, дедуп — у вызывающего
	ClashSecret   string
	GeoIPDir      string   // State: там geoip-<имя>.srs (из конфига) и geoip-ru-embedded.srs (вшитая копия); "" — списков нет
	LANNets       []string // подсети ЛВС, которые берёт наш TUN (после уступки чужим маршрутам); учитывается при LANNetsSet
	LANNetsSet    bool
	LANFake       []string // домены ЛВС, которым нужен fake-IP (подсеть занята чужой сетью, исход пробы не «та же»); пусто — настоящие адреса
	LANSocks      string   // "127.0.0.1:port" внутреннего SOCKS (Forwarder.InternalSocks); "" — LAN недоступен
	DefaultIface  string   // физический внешний интерфейс (route.default_interface); "" — auto_detect_interface
	PhysIface     string   // физический интерфейс (Wi-Fi/Ethernet) независимо от чужого VPN; при ForeignVPN мосты VPN привязаны к нему
	ExcludeIPs    []string // IP сервера, входов, мостов, DNS ПК — route_exclude_address (vpn.py 273–291)
	Effective     Effective
	DNSDirect     bool     // fallback DNS: удалённый DoH недоступен (мосты/выход не подтверждены, без галочки lockExit) — запросы идут напрямую через запасной resolver
	VPNBlock      bool     // VPN перекрывает интернет (этап 3a, vpn.lockExit): всё, что не исключено, отклоняется; свой процесс программы идёт через vpn-out для проверок
	ForeignVPN    bool     // наш VPN идёт поверх чужого (Happ): только TCP/TLS мосты
	LogFile       string   // файл журнала VPN sing-box уровня info (только под чужим VPN, для разбора); "" — warn в stderr
	PathRank      []string // пути канала, прошедшие свежий замер/гонку, победитель первым (nil — нет данных)
	ExcludeFinals []string // мосты VPN, исключённые после неверного выхода/провала пробы (событие, не таймер)
	VPNSplit      int      // нарезка route_address VPN блоками /N (этап 1b); 0/1 — стандартные 0/1+128/1
}

// Part — вклад части в конфиг sing-box.
type Part struct {
	Inbounds     []map[string]any
	Outbounds    []map[string]any
	Rules        []map[string]any // вставляются ПОСЛЕ правил канала (порядок — блок C, C3)
	RuleSets     []map[string]any
	RouteExclude []string
	Final        string         // route.final ("" — не задавать); VPN: vpn-out
	FindProcess  bool           // route.find_process (правила process_name)
	DNS          map[string]any // секция dns верхнего уровня (nil — не задавать); тогда route.default_domain_resolver=dns-sys
}

type Singbox interface {
	Component
	Ready() <-chan struct{}
	ChanAddr() string
	PathNames() []string // имена путей селектора chan
	Effective() Effective
	Apply(ctx context.Context, e Effective) error // .new → check → замена → перезапуск; ошибка check — прежнее остаётся
	Clash(ctx context.Context, method, path string, body, out any) error
}
