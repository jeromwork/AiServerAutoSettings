package api

type AutostartSpec struct {
	Kind    string                     // schtasks | systemd | launchd
	Path    string                     // путь файла задания/unit/plist
	Content string                     // текст (для schtasks — XML задачи)
	Query   []string                   // argv проверки «задача зарегистрирована» (код 0); nil — достаточно файла Path
	Reload  []string                   // argv после записи файла (systemd daemon-reload); nil — не нужно
	Install []string                   // argv (включить автозапуск без запуска сейчас)
	Remove  []string                   // argv
	Enable  []string                   // argv включить (без запуска)
	Disable []string                   // argv выключить
	Export  []string                   // argv: вывести реальное содержимое задачи (schtasks /XML); nil — не сверять с ОС
	Matches func(exported string) bool // годится ли выведенное содержимое; нет — задачу заменить (чужая/ручная/устаревшая)
	Stale   [][]string                 // argv удаления старых/чужих задач под другими именами (ошибки игнорируются)
}

type Iface struct {
	Name         string
	Up           bool
	Addrs        []string
	DefaultRoute bool
	Desc         string // описание адаптера (Windows: Description)
	Metric       int    // метрика маршрута по умолчанию (меньше — предпочтительнее)
}

// SysProxy — системный прокси пользователя (браузеры ходят через него мимо TUN-маршрутов). Supported=false — ОС не определяет.
type SysProxy struct {
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	Server    string `json:"server,omitempty"` // как в ОС: "127.0.0.1:7890" или "http=h:p;https=h:p;socks=h:p"
	PAC       string `json:"pac,omitempty"`    // адрес PAC-скрипта (только показываем, не исполняем)
}

type Platform interface {
	OS() string
	Arch() string
	DefaultHome() string
	IsAdmin() bool
	RunAsUser(cfg ControlCfg) (string, error)
	NewShell(log Logger, pr Procs, runAs string) Shell
	OpenBrowser(url, runAs string) error
	Autostart(binPath, home string, inst8 string) AutostartSpec
	Interfaces() ([]Iface, error)
	ExitIface(addr string) string // интерфейс выхода к "ip:port" по таблице маршрутов ОС ("" — не определён)
	SystemProxy() SysProxy        // системный прокси (только чтение)
	ForeignVPN() string           // имя чужого VPN-интерфейса (маршрут к 1.1.1.1), "" — нет
}

// LANOps — платформенные изменения для ЛВС (N2). Каждое — через Traces (Kind nrpt/hosts/dns), только при Mode.AllowsSystemChanges.
type LANOps interface {
	ApplyDomains(domains []string, dnsServer string) error // NRPT (Windows) / resolvectl domain на своём адаптере (Linux) / /etc/resolver (Mac)
	RemoveAll() error
}
