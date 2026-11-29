// Package geoip получает списки адресов «напрямую» (sing-box rule-set binary), которые поставляет конфиг:
// сначала с нашего сервера через канал, затем по запасному URL; файл принимается только при совпадении SHA-256.
package geoip

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"remoteagents/internal/api"
)

const (
	maxSize = 16 << 20
	// attemptDeadline — дедлайн одной попытки (источника); списки малы (сотни КБ), дольше — источник считаем недоступным.
	attemptDeadline = 90 * time.Second
)

// Path — State/geoip-<name>.srs.
func Path(state, name string) string { return filepath.Join(state, "geoip-"+name+".srs") }

// Have: файл списка на месте и его SHA-256 совпадает с конфигом.
func Have(state string, l api.GeoIPList) bool {
	b, err := os.ReadFile(Path(state, l.Name))
	return err == nil && sum(b) == strings.ToLower(l.SHA256)
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Fetcher — источники. Server == nil: канал не up (нашего сервера нет). Plain == nil — http.DefaultClient.
type Fetcher struct {
	State      string
	Server     *http.Client // транспорт с DialContext через канал; только 127.0.0.1:8199 сервера
	ServerBase string       // "http://127.0.0.1:8199"
	Plain      *http.Client
}

// Ensure приводит файл списка к конфигу. changed=true — записан новый файл. Совпал SHA — ничего не качает.
func (f *Fetcher) Ensure(ctx context.Context, l api.GeoIPList) (changed bool, err error) {
	if Have(f.State, l) {
		return false, nil
	}
	want := strings.ToLower(l.SHA256)
	var errs []string
	try := func(client *http.Client, address, src string) bool {
		data, e := get(ctx, client, address)
		if e == nil && sum(data) != want {
			e = fmt.Errorf("sha256 mismatch: got %s", sum(data)[:12])
		}
		if e != nil {
			errs = append(errs, src+": "+e.Error())
			return false
		}
		if e = write(f.State, l.Name, data); e != nil {
			errs = append(errs, src+": "+e.Error())
			return false
		}
		return true
	}
	if l.Path != "" && f.Server != nil && f.ServerBase != "" {
		if try(f.Server, strings.TrimRight(f.ServerBase, "/")+"/"+strings.TrimLeft(l.Path, "/"), "server") {
			return true, nil
		}
	}
	if l.URL != "" {
		c := f.Plain
		if c == nil {
			c = http.DefaultClient
		}
		if try(c, l.URL, "url") {
			return true, nil
		}
	}
	if len(errs) == 0 {
		return false, errors.New("no source available (channel down, no url)")
	}
	return false, errors.New(strings.Join(errs, "; "))
}

func get(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid URL")
	}
	ctx, cancel := context.WithTimeout(ctx, attemptDeadline) // timer-ok: A дедлайн одной попытки
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "remoteagents-v3")
	resp, err := client.Do(req) // gzip прозрачно: транспорт сам просит и распаковывает
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return nil, errors.New("got a page instead of a file")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSize {
		return nil, errors.New("file too large")
	}
	return data, nil
}

func write(state, name string, data []byte) error {
	if err := os.MkdirAll(state, 0o755); err != nil {
		return err
	}
	path := Path(state, name)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
