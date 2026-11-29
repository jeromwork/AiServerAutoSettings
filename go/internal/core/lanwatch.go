package core

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/forward"
	"remoteagents/internal/platform"
)

// lanDebounce — пауза после последнего события сети перед пересчётом подсетей ЛВС (одна отложенная проверка, не опрос).
const lanDebounce = 2 * time.Second

// lanWatch — следит за тем, что чужие маршруты (VPN, кабель, домашняя сеть) занимают части подсетей ЛВС:
// после события сети пересчитывает Decide; изменился набор «наше» — apply (пересборка ЛВС), изменились уступленные части —
// события lan-ceded / lan-restored в журнал.
type lanWatch struct {
	compute func() ([]netip.Prefix, []forward.Ceded)         // живые маршруты → решение
	apply   func(ctx context.Context)                        // набор ours изменился
	onCeded func(ctx context.Context, ceded []forward.Ceded) // после каждого пересчёта: что уступлено (проба «та же сеть»)
	log     api.Logger

	inited bool
	ours   string
	ceded  map[string]string // prefix -> iface
}

func prefixKey(ps []netip.Prefix) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = p.String()
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}

// check пересчитывает решение; первый вызов — только запоминает (и журналирует уже уступленное).
func (w *lanWatch) check(ctx context.Context) {
	ours, ceded := w.compute()
	cur := map[string]string{}
	for _, c := range ceded {
		cur[c.Prefix.String()] = c.Iface
	}
	for p, ifc := range cur {
		if old, ok := w.ceded[p]; !ok || old != ifc {
			w.log.Info("lan-ceded", "prefix", p, "iface", ifc)
		}
	}
	for p, ifc := range w.ceded {
		if _, ok := cur[p]; !ok {
			w.log.Info("lan-restored", "prefix", p, "iface", ifc)
		}
	}
	key := prefixKey(ours)
	changed := w.inited && key != w.ours
	w.ceded, w.ours, w.inited = cur, key, true
	if changed {
		w.apply(ctx)
	}
	if w.onCeded != nil {
		w.onCeded(ctx, ceded)
	}
}

// run — baseline, затем пересчёт на каждое (уже сглаженное) событие; закрывается с ctx или каналом событий.
func (w *lanWatch) run(ctx context.Context, events <-chan struct{}) {
	w.check(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-events:
			if !ok {
				return
			}
			w.check(ctx)
		}
	}
}

// liveRoutes — живая таблица маршрутов ПК; ошибка чтения — nil (подсети не уступаются, как до L2).
func liveRoutes() []forward.Route {
	rs, err := platform.LiveRoutes()
	if err != nil {
		return nil
	}
	return rs
}
