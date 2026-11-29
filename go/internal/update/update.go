// Package update downloads authenticated candidates; the caller owns LockOp and restart policy.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"remoteagents/internal/api"
)

const maxBinary = 100 << 20
const maxMetadata = 1 << 20
const namespace = "ra3-release"

var versionPattern = regexp.MustCompile(api.VersionRe)
var releasePattern = regexp.MustCompile(`^3\.0\.([0-9]+)$`)

type Options struct {
	Repo, Channel string
	Signers       []string
	Plat          api.Platform
	Interval      time.Duration
	BaseURL       string
	// Таймауты сети (0 = по умолчанию): соединение (с DNS), TLS, ответ сервера, общий срок проверки.
	DialTimeout, TLSTimeout, HeaderTimeout, CheckTimeout time.Duration
	// IdleTimeout — сколько ждать байтов тела при скачивании (0 = 30 с); общего срока на скачивание нет.
	IdleTimeout time.Duration
	// Server — копия выпуска на нашем сервере, доступная через канал; пробуется раньше GitHub (nil — только GitHub).
	Server *ServerSource
}

// ServerSource: файлы выпуска на сервере (ra-lab) по HTTP поверх канала (Dial идёт через ssh-канал к 127.0.0.1 сервера).
type ServerSource struct {
	Base  string // http://127.0.0.1:8199/ra-releases/v3-latest
	Dial  func(ctx context.Context, network, addr string) (net.Conn, error)
	Ready func() bool // канал up
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

type progressKey struct{}

// WithProgress: ход обновления по шагам (stage — как у событий "update": checking | downloading ...).
func WithProgress(ctx context.Context, fn func(stage, text string)) context.Context {
	return context.WithValue(ctx, progressKey{}, fn)
}

type bytesKey struct{}

// WithBytes: ход скачивания в байтах (done из total; total 0 — размер неизвестен). Вызывается по мере поступления данных,
// не чаще ~2 раз в секунду, и один раз в конце.
func WithBytes(ctx context.Context, fn func(done, total int64)) context.Context {
	return context.WithValue(ctx, bytesKey{}, fn)
}

func stepBytes(ctx context.Context, done, total int64) {
	if fn, ok := ctx.Value(bytesKey{}).(func(done, total int64)); ok && fn != nil {
		fn(done, total)
	}
}

func step(ctx context.Context, stage, text string) {
	if fn, ok := ctx.Value(progressKey{}).(func(stage, text string)); ok && fn != nil {
		fn(stage, text)
	}
}

// netErr: понятный текст сетевой ошибки с именем узла.
func netErr(host string, err error) string {
	var dns *net.DNSError
	var ne net.Error
	switch {
	case errors.As(err, &dns):
		return "DNS не отвечает: " + host
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) || strings.Contains(err.Error(), "awaiting headers"):
		return "нет ответа за отведённое время: " + host
	case strings.Contains(err.Error(), "connection refused"):
		return "соединение отклонено: " + host
	}
	return host + ": " + err.Error()
}

type updater struct {
	stageMu  sync.Mutex
	p        api.Paths
	log      api.Logger
	o        Options
	client   *http.Client
	keys     []ssh.PublicKey
	os, arch string
	srvHTTP  *http.Client
}

// ErrConfigRejected: кандидат не принял текущий конфиг (старый выпуск без config check --current и т.п.).
var ErrConfigRejected = errors.New("config rejected by candidate")

func fail(code, reason string) error { return fmt.Errorf("update: %s: %s", code, reason) }

var _ api.Updater = (*updater)(nil)

func parsePublicKey(line string) (ssh.PublicKey, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil, nil
	}
	fields := strings.Fields(line)
	keyIdx := -1
	for i, f := range fields {
		if strings.HasPrefix(f, "ssh-") || strings.HasPrefix(f, "ecdsa-") {
			keyIdx = i
			break
		}
	}
	var keyLine string
	if keyIdx >= 0 {
		keyLine = strings.Join(fields[keyIdx:], " ")
	} else {
		keyLine = line
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(keyLine))
	if err != nil {
		return nil, err
	}
	return pub, nil
}

func New(p api.Paths, log api.Logger, o Options) (api.Updater, error) {
	if p.Tmp == "" || p.Versions == "" || p.Home == "" {
		return nil, fail("paths", "home, tmp and versions are required")
	}
	if o.Channel == "" {
		o.Channel = "v3-latest"
	}
	if o.BaseURL == "" {
		o.BaseURL = "https://api.github.com"
	}
	base, err := url.Parse(o.BaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") || base.RawQuery != "" || base.Fragment != "" || base.User != nil {
		return nil, fail("url", "invalid release API base")
	}
	parts := strings.Split(o.Repo, "/")
	if len(parts) != 2 || !versionPattern.MatchString(parts[0]) || !versionPattern.MatchString(parts[1]) {
		return nil, fail("repo", "expected owner/repository")
	}
	u := &updater{p: p, log: log, o: o, os: runtime.GOOS, arch: runtime.GOARCH}
	if o.Plat != nil {
		u.os, u.arch = o.Plat.OS(), o.Plat.Arch()
	}
	for _, entry := range o.Signers {
		for _, line := range strings.Split(entry, "\n") {
			pub, err := parsePublicKey(line)
			if err != nil {
				return nil, fail("signers", "invalid release public key: "+err.Error())
			}
			if pub != nil {
				u.keys = append(u.keys, pub)
			}
		}
	}
	dialCtx := newDialContext(orDur(o.DialTimeout, 8*time.Second), 15*time.Second, systemLookup, fallbackLookup)
	u.client = &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialCtx,
			TLSHandshakeTimeout:   orDur(o.TLSTimeout, 8*time.Second),
			ResponseHeaderTimeout: orDur(o.HeaderTimeout, 10*time.Second),
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fail("http", "too many redirects")
			}
			if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fail("http", "insecure redirect")
			}
			return nil
		},
	}
	if s := o.Server; s != nil && s.Dial != nil && s.Base != "" {
		if sb, err := url.Parse(s.Base); err != nil || sb.Host == "" || sb.Scheme != "http" {
			return nil, fail("url", "invalid server release base")
		}
		u.srvHTTP = &http.Client{
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           s.Dial,
				ResponseHeaderTimeout: orDur(o.HeaderTimeout, 15*time.Second),
				IdleConnTimeout:       30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return u, nil
}

func (u *updater) ReceiveDev(ctx context.Context, body io.Reader, sha256Hex, version string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fail("cancelled", err.Error())
	}
	// HTTP bodies and pipes can unblock Read on Close. An arbitrary io.Reader
	// has no cancellation operation; it must itself honor the caller's context.
	if closer, ok := body.(io.ReadCloser); ok {
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	if !versionPattern.MatchString(version) {
		return "", fail("version", "invalid version: "+version)
	}
	expectedSha := strings.ToLower(strings.TrimSpace(sha256Hex))
	if len(expectedSha) != 64 {
		return "", fail("sha256", "invalid sha256 length")
	}
	if _, err := hex.DecodeString(expectedSha); err != nil {
		return "", fail("sha256", "invalid sha256 hex: "+err.Error())
	}
	if err := os.MkdirAll(u.p.Tmp, 0700); err != nil {
		return "", fail("tmp", "cannot create tmp directory: "+err.Error())
	}
	suffix := ".tmp"
	if u.os == "windows" {
		suffix = ".exe"
	}
	tmpFile, err := os.CreateTemp(u.p.Tmp, "candidate-*"+suffix)
	if err != nil {
		return "", fail("tmp", "cannot create temporary candidate file: "+err.Error())
	}
	candPath := tmpFile.Name()

	var success bool
	defer func() {
		if !success {
			_ = tmpFile.Close()
			_ = os.Remove(candPath)
		}
	}()

	hasher := sha256.New()
	writer := io.MultiWriter(tmpFile, hasher)
	written, err := io.Copy(writer, io.LimitReader(&contextReader{ctx: ctx, r: body}, maxBinary+1))
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if closeErr := tmpFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fail("io", "error writing candidate: "+err.Error())
	}
	if written > maxBinary {
		return "", fail("size", "binary exceeds 100 MiB")
	}
	if written == 0 {
		return "", fail("size", "candidate binary is empty")
	}
	actualSha := hex.EncodeToString(hasher.Sum(nil))
	if actualSha != expectedSha {
		return "", fail("sha256", fmt.Sprintf("checksum mismatch: got %s, want %s", actualSha, expectedSha))
	}
	if err := os.Chmod(candPath, 0700); err != nil { // #nosec G302 -- authenticated candidate requires owner execute permission.
		return "", fail("chmod", err.Error())
	}
	success = true
	return candPath, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
