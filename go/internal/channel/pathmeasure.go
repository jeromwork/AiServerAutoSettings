package channel

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Замер путей селектора chan — по реальной работе канала: SSH-рукопожатие до 109 через вход пути + ответ сервера на
// keepalive@openssh.com (та же проверка, что в гонке, raceVerify). Синтетических целей (127.0.0.1:1080, gstatic) нет.
// Запускается только по событиям (старт канала, смена сети, смена чужого VPN, обрыв сессии), периодических опросов нет.
var measureTimeout = 5 * time.Second

const (
	// Гистерезис: с живого пути уходим, только если новый быстрее и на долю, и на абсолют.
	hystRatio = 0.7
	hystMinMs = 30
)

// measurePaths — задержка в мс по каждому пути; путь без ответа в карте отсутствует.
func (c *chn) measurePaths(names []string) map[string]int {
	if c.measureFn != nil {
		return c.measureFn(names)
	}
	r := c.racer()
	if r == nil {
		return nil
	}
	var mu sync.Mutex
	out := map[string]int{}
	var wg sync.WaitGroup
	for _, n := range names {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), measureTimeout)
			defer cancel()
			t := time.Now()
			cl, _, err := c.dialPath(ctx, r, n)
			if err != nil {
				return
			}
			defer cl.Close()
			if raceVerify(ctx, cl) != nil {
				return
			}
			mu.Lock()
			out[n] = max(int(time.Since(t).Milliseconds()), 1)
			mu.Unlock()
		}(n)
	}
	wg.Wait()
	return out
}

// pickByMeasure — чистый выбор: самый быстрый рабочий не-плохой путь; живой cur сохраняется, пока выигрыш
// меньше гистерезиса. ok=false — рабочих замеров нет, нужен порядок по рангу.
func pickByMeasure(names []string, ms map[string]int, bad func(string) bool, cur string) (string, bool) {
	best := ""
	for _, n := range names { // порядок по рангу решает ничьи
		if ms[n] <= 0 || bad(n) {
			continue
		}
		if best == "" || ms[n] < ms[best] {
			best = n
		}
	}
	if best == "" {
		return "", false
	}
	if cur != "" && cur != best && ms[cur] > 0 && !bad(cur) {
		if float64(ms[best]) > float64(ms[cur])*hystRatio || ms[cur]-ms[best] < hystMinMs {
			return cur, true
		}
	}
	return best, true
}

func (c *chn) isBad(n string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.badUntil[n])
}

// choosePath замеряет пути и выбирает; cur — путь живой сессии ("" — сессии нет). Пишет в журнал.
func (c *chn) choosePath(names []string, cur string) string {
	now := time.Now()
	ms := c.measurePaths(names)
	var parts []string
	for _, n := range names {
		if v, ok := ms[n]; ok && v > 0 {
			parts = append(parts, n+"="+strconv.Itoa(v))
		} else {
			parts = append(parts, n+"=fail")
		}
	}
	pick, ok := pickByMeasure(names, ms, func(n string) bool { return c.isBad(n, now) }, cur)
	why := ""
	if !ok {
		pick, why = c.firstGood(names, now), " (замер не удался, порядок по рангу)"
	}
	c.setRank(names, ms, pick)
	c.log.Info("path-measure", "msg", "замер путей: "+strings.Join(parts, " ")+", выбран "+pick+why)
	return pick
}

// selectBest — замер и выбор пути селектора (если не закреплён другой); cur — путь живой сессии для гистерезиса.
func (c *chn) selectBest(cur string) string {
	if c.sb == nil || c.o.Mode.NoSingbox {
		return ""
	}
	c.mu.Lock()
	pinned := time.Now().Before(c.pinned)
	c.mu.Unlock()
	names := c.sb.PathNames()
	if pinned || len(names) == 0 {
		return ""
	}
	pick := c.choosePath(names, cur)
	_ = c.selectPath(pick)
	return pick
}

// remeasureLive — событие под живой сессией (смена сети/чужого VPN): замер в фоне только обновляет ранги
// (setRank) для будущих кругов. Живую сессию НЕ переключаем: замер текущего пути во время смены подложки
// ложно fail. Переключение живого пути — только по verifier (session-dead), keepalive-loss, path-unstable.
// Не опрос: вызывается только из события.
func (c *chn) remeasureLive() {
	if c.sb == nil || c.o.Mode.NoSingbox {
		return
	}
	go c.remeasureLiveRun()
}

func (c *chn) remeasureLiveRun() {
	c.mu.Lock()
	pinned := time.Now().Before(c.pinned)
	cur, up := c.st.Path, c.st.State == "up"
	c.mu.Unlock()
	names := c.sb.PathNames()
	if pinned || !up || len(names) < 2 {
		return
	}
	c.choosePath(names, cur) // пишет ранги и журнал; handover не запрашивает
}

// setRank запоминает итог замера: прошедшие пути по возрастанию задержки, выбранный — первым.
func (c *chn) setRank(names []string, ms map[string]int, pick string) {
	var ok []string
	for _, n := range names {
		if ms[n] > 0 {
			ok = append(ok, n)
		}
	}
	sort.SliceStable(ok, func(i, j int) bool { return ms[ok[i]] < ms[ok[j]] })
	if pick != "" {
		out := []string{pick}
		for _, n := range ok {
			if n != pick {
				out = append(out, n)
			}
		}
		if ms[pick] > 0 {
			ok = out
		}
	}
	c.mu.Lock()
	c.rank = ok
	c.mu.Unlock()
}

// PathRank — пути, прошедшие последний замер (победитель первым); nil — замера не было.
func (c *chn) PathRank() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.rank...)
}
