package core

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"remoteagents/internal/geoip"
)

// geoipState — тревога geoip-missing складывается из двух событий: рендер VPN (какого файла нет) и неудачная загрузка (sha/сеть).
type geoipState struct {
	mu      sync.Mutex
	render  []string          // списки без файла по последнему рендеру VPN
	failed  map[string]string // список → причина последней неудачной загрузки
	running sync.Mutex        // одна загрузка за раз
}

// geoipAlert — вызывается рендером VPN (при смене набора не полученных списков).
func (c *core) geoipAlert(missing []string) {
	c.geo.mu.Lock()
	c.geo.render = missing
	c.geoipRaiseLocked()
	c.geo.mu.Unlock()
}

func (c *core) geoipRaiseLocked() {
	set := map[string]bool{}
	for _, n := range c.geo.render {
		set[n] = true
	}
	for n := range c.geo.failed {
		set[n] = true
	}
	if len(set) == 0 {
		c.alertClear(AlertGeoIPMissing)
		return
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	c.alertSet(AlertGeoIPMissing, AlertWarn, "РФ напрямую: не получен список адресов: "+strings.Join(names, ", "))
}

func (c *core) geoipFetcher() *geoip.Fetcher {
	f := &geoip.Fetcher{State: c.p.State, ServerBase: "http://" + serverReleaseAddr}
	if c.channelUp() {
		f.Server = &http.Client{Transport: &http.Transport{DialContext: c.serverDial, ResponseHeaderTimeout: 15 * time.Second}}
	}
	f.Plain = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 15 * time.Second, TLSHandshakeTimeout: 10 * time.Second}}
	return f
}

// syncGeoIP — события: применение конфига (старт ядра), канал up. Для каждого списка конфига: sha совпал — ничего;
// иначе наш сервер через канал, затем url. После новой записи — перезапуск только процесса VPN (канал не трогаем).
func (c *core) syncGeoIP(ctx context.Context, why string) {
	cfg := c.cfg
	if cfg == nil || len(cfg.VPN.Direct.Lists) == 0 {
		return
	}
	c.geo.running.Lock()
	defer c.geo.running.Unlock()
	f := c.geoipFetcher()
	changed := false
	for _, l := range cfg.VPN.Direct.Lists {
		ch, err := f.Ensure(ctx, l)
		c.geo.mu.Lock()
		if err != nil {
			if c.geo.failed == nil {
				c.geo.failed = map[string]string{}
			}
			c.geo.failed[l.Name] = err.Error()
			c.log.Warn("vpn.geoip.fetch-failed", "list", l.Name, "why", why, "err", err.Error())
		} else {
			delete(c.geo.failed, l.Name)
			if ch {
				c.log.Info("vpn.geoip.fetched", "list", l.Name, "why", why)
			}
		}
		c.geoipRaiseLocked()
		c.geo.mu.Unlock()
		changed = changed || ch
	}
	if changed && c.tun != nil {
		c.tun.geoipChanged(ctx)
	}
}
