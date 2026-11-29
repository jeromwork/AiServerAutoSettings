package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"remoteagents/internal/api"
	"remoteagents/internal/api/fake"
)

func TestSyncGeoIPAlertOnBadSHAClearedOnReceive(t *testing.T) {
	good := []byte("list")
	h := sha256.Sum256(good)
	body := []byte("tampered")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer s.Close()
	c := &core{alerts: NewAlertSet(), log: &fake.Logger{}, p: api.Paths{State: t.TempDir()}}
	c.cfg = &api.Config{VPN: api.VPNCfg{Direct: api.VPNDirect{Lists: []api.GeoIPList{{Name: "ru", SHA256: hex.EncodeToString(h[:]), URL: s.URL}}}}}
	c.syncGeoIP(context.Background(), "test")
	l := c.alerts.List()
	if len(l) != 1 || l[0].ID != AlertGeoIPMissing || l[0].Level != AlertWarn || !strings.Contains(l[0].Text, "ru") {
		t.Fatalf("ждали warn geoip-missing: %+v", l)
	}
	body = good
	c.syncGeoIP(context.Background(), "test")
	if l = c.alerts.List(); len(l) != 0 {
		t.Fatalf("тревога не снята после получения: %+v", l)
	}
}
