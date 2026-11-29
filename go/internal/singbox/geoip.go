package singbox

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"

	"remoteagents/internal/api"
	"remoteagents/internal/geoip"
)

// embeddedGeoIPFile — вшитая копия ru (запасная); списки из конфига лежат отдельно: geoip-<имя>.srs (internal/geoip).
const embeddedGeoIPFile = "geoip-ru-embedded.srs"

type geoSet struct{ tag, path string }

func regular(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// geoipSets — rule_set для рендера VPN и имена не полученных списков.
// Нет списков в конфиге (нет поля/true/строка/массив) — вшитый ru (запасной) или ранее записанный geoip-ru.srs.
// Списки из конфига: файл State/geoip-<имя>.srs; нет файла — для ru берётся вшитая копия, но список считается не полученным.
func geoipSets(rc api.RenderContext) (sets []geoSet, missing []string) {
	if rc.GeoIPDir == "" || !vpnGeoIP(rc.Cfg.VPN.Direct.GeoIP) {
		return nil, nil
	}
	emb := filepath.Join(rc.GeoIPDir, embeddedGeoIPFile)
	lists := rc.Cfg.VPN.Direct.Lists
	if len(lists) == 0 {
		for _, p := range []string{emb, geoip.Path(rc.GeoIPDir, "ru")} {
			if regular(p) {
				return []geoSet{{"geoip-ru", p}}, nil
			}
		}
		return nil, []string{"ru"}
	}
	for _, l := range lists {
		switch p := geoip.Path(rc.GeoIPDir, l.Name); {
		case regular(p):
			sets = append(sets, geoSet{"geoip-" + l.Name, p})
		case l.Name == "ru" && regular(emb):
			sets = append(sets, geoSet{"geoip-ru", emb})
			missing = append(missing, l.Name)
		default:
			missing = append(missing, l.Name)
		}
	}
	return sets, missing
}

// ensureGeoIP кладёт вшитый geoip-ru.srs в State атомарно, если файла нет или sha отличается.
// Вызывается при старте ядра, до первого рендера VPN. Без вшитых данных ничего не делает.
func (s *box) ensureGeoIP() {
	if len(embeddedGeoIP) == 0 || s.p.State == "" {
		return
	}
	path := filepath.Join(s.p.State, embeddedGeoIPFile)
	if cur, err := os.ReadFile(path); err == nil && sha256.Sum256(cur) == sha256.Sum256(embeddedGeoIP) {
		return
	}
	if err := os.MkdirAll(s.p.State, 0o755); err != nil {
		s.log.Warn("vpn.geoip.write-failed", "err", err.Error())
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, embeddedGeoIP, 0o644); err != nil {
		s.log.Warn("vpn.geoip.write-failed", "err", err.Error())
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		s.log.Warn("vpn.geoip.write-failed", "err", err.Error())
		return
	}
	s.log.Info("vpn.geoip.written", "bytes", len(embeddedGeoIP))
}

// noteGeoIP: рендер VPN сообщает, какие списки не получены (пусто — все на месте). Журнал и событие — только при смене.
func (s *box) noteGeoIP(missing []string) {
	key := strings.Join(missing, ",")
	if s.geoKnown && s.geoMissing == key {
		return
	}
	s.geoKnown, s.geoMissing = true, key
	if len(missing) > 0 {
		s.log.Warn("vpn.geoip.missing", "lists", key)
	}
	if s.o.OnGeoIP != nil {
		go s.o.OnGeoIP(missing) // только при смене состояния — порядок горутин не важен
	}
}
