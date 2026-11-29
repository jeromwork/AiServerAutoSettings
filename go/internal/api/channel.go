package api

import (
	"context"
	"io"
	"net"
	"time"
)

type AgentHost interface {
	Serve(l net.Listener)
	Token() string
}

type ChannelState struct {
	State    string    `json:"state"` // waiting | connecting | up | down
	Path     string    `json:"path"`
	Reason   string    `json:"reason"`
	Since    time.Time `json:"since"`
	Session  int       `json:"session"`
	RoundEnd bool      `json:"roundEnd,omitempty"` // down: круг по всем путям закончен неудачей (не промежуточный путь)
	Busy     bool      `json:"busy,omitempty"`     // roundEnd при живом транспорте: сервер оборвал все рукопожатия (перегрузка)
}

type Channel interface {
	Component
	State() ChannelState
	Subscribe() (<-chan ChannelState, func())
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	Exec(ctx context.Context, cmd string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	ForcePath(name string) error // повтор uplink.force: selector + закрепить до события + разорвать ssh для переподключения
}

// HandoverResult — итог перевода сессии канала на путь, который ядро дозванивает само, перед сменой режима нашего VPN.
type HandoverResult struct {
	Need     bool   // сессия шла через локальный sing-box (иначе переводить нечего, остальные поля пусты)
	From, To string // пути
	Skip     bool   // нет работающего пути: переход не пробовали
	OK       bool   // новая сессия подтверждена
	Why      string // причина неудачи/пропуска
}
