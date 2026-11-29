package singbox

import (
	"crypto/sha256"
	"os"
	"path/filepath"
)

// ensureGeoIP кладёт вшитый geoip-ru.srs в State атомарно, если файла нет или sha отличается.
// Вызывается при старте ядра, до первого рендера VPN. Без вшитых данных ничего не делает.
func (s *box) ensureGeoIP() {
	if len(embeddedGeoIP) == 0 || s.p.State == "" {
		return
	}
	path := filepath.Join(s.p.State, "geoip-ru.srs")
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

// noteGeoIP: рендер VPN сообщает, что список нужен, но файла нет (missing) / он на месте. Журнал — только при смене.
func (s *box) noteGeoIP(missing bool) {
	if s.geoKnown && s.geoMissing == missing {
		return
	}
	s.geoKnown, s.geoMissing = true, missing
	if missing {
		s.log.Warn("vpn.geoip.missing", "path", s.rc.GeoIPPath)
	}
	if s.o.OnGeoIP != nil {
		go s.o.OnGeoIP(missing) // только при смене состояния — порядок горутин не важен
	}
}
