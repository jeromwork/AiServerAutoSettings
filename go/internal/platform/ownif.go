package platform

import (
	"strings"
	"sync"

	"remoteagents/internal/api"
)

// Свои TUN-адаптеры (ra3-<id>-vpn / -lan; на macOS имя utunN выдаёт ОС — узнаём по нашим адресам). Их появление и исчезновение
// сторож сети не считает сменой сети (события, которые вызвали мы сами).
const (
	ownVPNAddr = "172.19.8.1/"
	ownLANAddr = "172.19.9.1/"
)

var (
	ownMu    sync.RWMutex
	ownNames = map[string]bool{} // имена, найденные по нашим адресам (нижний регистр)
)

// IsOwnIface — интерфейс наш: имя ra3-… (любой экземпляр, в том числе убитого процесса) или найденный по нашему адресу.
func IsOwnIface(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if strings.HasPrefix(n, "ra3-") {
		return true
	}
	ownMu.RLock()
	defer ownMu.RUnlock()
	return ownNames[n]
}

// RefreshOwnIfaces — запомнить интерфейсы, на которых стоят наши адреса TUN; забыть те, где адреса уже нет (имя utunN переиспользуется).
func RefreshOwnIfaces(ifs []api.Iface) {
	ownMu.Lock()
	defer ownMu.Unlock()
	for _, f := range ifs {
		n := strings.ToLower(f.Name)
		if hasOwnAddr(f.Addrs) {
			ownNames[n] = true
		} else if ownNames[n] {
			delete(ownNames, n)
		}
	}
}

func hasOwnAddr(addrs []string) bool {
	for _, a := range addrs {
		if strings.HasPrefix(a, ownVPNAddr) || strings.HasPrefix(a, ownLANAddr) {
			return true
		}
	}
	return false
}

// netEvent — одно событие сети в виде, общем для ОС: индекс интерфейса, имя (если пришло в самом событии), удаление.
type netEvent struct {
	Index int
	Name  string
	Del   bool
}

// ifNames — кеш «индекс -> имя»: удалённый интерфейс по индексу уже не найти, а его имя нужно для решения «наш/чужой».
type ifNames struct {
	mu     sync.Mutex
	byIdx  map[int]string
	lookup func(int) string // имя по индексу у ОС ("" — нет)
}

func newIfNames(lookup func(int) string) *ifNames {
	return &ifNames{byIdx: map[int]string{}, lookup: lookup}
}

func (n *ifNames) name(ev netEvent) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ev.Name != "" {
		n.byIdx[ev.Index] = ev.Name
	}
	nm := n.byIdx[ev.Index]
	if !ev.Del && ev.Name == "" && ev.Index > 0 && n.lookup != nil {
		if cur := n.lookup(ev.Index); cur != "" { // живое имя важнее кеша: индекс мог достаться другому интерфейсу
			nm = cur
			n.byIdx[ev.Index] = cur
		}
	}
	if ev.Del {
		delete(n.byIdx, ev.Index)
	}
	return nm
}

// anyForeign — среди событий есть не про наши адаптеры (или неизвестное: не угадываем, считаем чужим).
func (n *ifNames) anyForeign(evs []netEvent) bool {
	foreign := len(evs) == 0
	for _, ev := range evs {
		if ev.Index <= 0 || !IsOwnIface(n.name(ev)) {
			foreign = true
		}
	}
	return foreign
}
