//go:build geoip_embed

package singbox

import _ "embed"

// build.sh кладёт сюда проверенный по sha256 geoip-ru.srs (third_party/geoip.lock.json).
//
//go:embed embedded/geoip-ru.srs
var embeddedGeoIP []byte
