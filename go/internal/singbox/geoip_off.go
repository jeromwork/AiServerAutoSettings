//go:build !geoip_embed

package singbox

// Сборка без тега geoip_embed (dev/тесты) списка РФ не несёт; боевая сборка build.sh всегда с тегом.
var embeddedGeoIP []byte
