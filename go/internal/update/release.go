package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hiddeco/sshsig"

	"remoteagents/internal/api"
)

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type manifest struct {
	release api.Release
	src     *source
	// gz — сжатая копия exe (gzip), если она есть в подписанных контрольных суммах и у источника.
	gzURL, gzSHA string
}

func hostOf(address string) string {
	if p, err := url.Parse(address); err == nil && p.Host != "" {
		return p.Host
	}
	return address
}

func (u *updater) metadata(ctx context.Context, src *source, address string) ([]byte, error) {
	resp, err := u.getVia(ctx, src, address, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > maxMetadata {
		return nil, fail("size", "metadata too large")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadata+1))
	if err != nil {
		return nil, fail("http", "metadata read failed: "+err.Error())
	}
	if len(b) > maxMetadata {
		return nil, fail("size", "metadata too large")
	}
	return b, nil
}

// signedManifest: описание выпуска из одного источника (GitHub API или копия на нашем сервере) с проверкой подписи.
func (u *updater) signedManifest(ctx context.Context, src *source) (*manifest, error) {
	if len(u.keys) == 0 {
		return nil, fail("signature", "invalid: no signers configured")
	}
	ctx, cancel := context.WithTimeout(ctx, orDur(u.o.CheckTimeout, 30*time.Second))
	defer cancel()
	binName := "remoteagents-" + u.os + "-" + u.arch
	if u.os == "windows" {
		binName += ".exe"
	}
	// urlOf: адрес файла выпуска у источника; для GitHub — из списка ассетов, для сервера — по имени.
	var urlOf func(name string) (string, bool)
	if src.name == srcServer {
		step(ctx, "checking", "Запрашиваю описание выпуска "+u.o.Channel+" у нашего сервера (через канал)...")
		base := strings.TrimRight(u.o.Server.Base, "/")
		urlOf = func(name string) (string, bool) { return base + "/" + name, true }
	} else {
		step(ctx, "checking", "Запрашиваю описание выпуска "+u.o.Channel+" у "+hostOf(u.o.BaseURL)+"...")
		endpoint := strings.TrimRight(u.o.BaseURL, "/") + "/repos/" + u.o.Repo + "/releases/tags/" + url.PathEscape(u.o.Channel)
		data, err := u.metadata(ctx, src, endpoint)
		if err != nil {
			return nil, err
		}
		var rel struct {
			Assets []asset `json:"assets"`
		}
		if err := json.Unmarshal(data, &rel); err != nil {
			return nil, fail("release", "invalid release JSON: "+err.Error())
		}
		assets := make(map[string]asset)
		for _, a := range rel.Assets {
			if _, ok := assets[a.Name]; ok {
				return nil, fail("release", "duplicate asset: "+a.Name)
			}
			assets[a.Name] = a
		}
		for _, n := range []string{"checksums.txt", "checksums.txt.sig", "version.txt", binName} {
			a, ok := assets[n]
			if !ok || a.URL == "" {
				return nil, fail("release", "missing asset "+n)
			}
			if a.Size < 0 || a.Size > maxBinary {
				return nil, fail("size", "invalid asset size")
			}
		}
		urlOf = func(name string) (string, bool) {
			a, ok := assets[name]
			if !ok || a.URL == "" || a.Size < 0 || a.Size > maxBinary {
				return "", false
			}
			return a.URL, true
		}
	}
	need := func(name string) (string, error) {
		a, ok := urlOf(name)
		if !ok {
			return "", fail("release", "missing asset "+name)
		}
		return a, nil
	}
	step(ctx, "checking", "Скачиваю контрольные суммы выпуска...")
	sumsURL, err := need("checksums.txt")
	if err != nil {
		return nil, err
	}
	checksums, err := u.metadata(ctx, src, sumsURL)
	if err != nil {
		return nil, err
	}
	sigURL, err := need("checksums.txt.sig")
	if err != nil {
		return nil, err
	}
	signature, err := u.metadata(ctx, src, sigURL)
	if err != nil {
		return nil, err
	}
	step(ctx, "checking", "Проверяю подпись выпуска...")
	sig, err := sshsig.Unarmor(signature)
	if err != nil {
		return nil, fail("signature", "invalid: unarmor failed: "+err.Error())
	}
	verified := false
	for _, key := range u.keys {
		if sshsig.Verify(bytes.NewReader(checksums), sig, key, sig.HashAlgorithm, namespace) == nil {
			verified = true
			break
		}
	}
	if !verified {
		return nil, fail("signature", "invalid")
	}
	sums := make(map[string]string)
	for _, line := range strings.Split(string(checksums), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return nil, fail("checksums", "invalid line in checksums.txt")
		}
		hash, err := hex.DecodeString(fields[0])
		if err != nil || len(hash) != sha256.Size {
			return nil, fail("checksums", "invalid sha256 in checksums.txt")
		}
		file := strings.TrimPrefix(fields[1], "*")
		file = filepath.Base(file)
		if _, ok := sums[file]; ok {
			return nil, fail("checksums", "duplicate filename in checksums.txt: "+file)
		}
		sums[file] = strings.ToLower(fields[0])
	}
	if _, ok := sums["version.txt"]; !ok {
		return nil, fail("checksums", "missing version.txt checksum")
	}
	if _, ok := sums[binName]; !ok {
		return nil, fail("checksums", "binary checksum missing")
	}
	step(ctx, "checking", "Подпись верна, читаю номер версии...")
	verURL, err := need("version.txt")
	if err != nil {
		return nil, err
	}
	versionData, err := u.metadata(ctx, src, verURL)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(versionData)
	if hex.EncodeToString(digest[:]) != sums["version.txt"] {
		return nil, fail("sha256", "version mismatch")
	}
	version := strings.TrimSpace(string(versionData))
	match := releasePattern.FindStringSubmatch(version)
	if !versionPattern.MatchString(version) || match == nil {
		return nil, fail("version", "invalid release version: "+version)
	}
	build, err := strconv.Atoi(match[1])
	if err != nil {
		return nil, fail("version", "invalid build: "+err.Error())
	}
	binURL, err := need(binName)
	if err != nil {
		return nil, err
	}
	m := &manifest{
		src: src,
		release: api.Release{
			Version: version,
			Build:   build,
			OS:      u.os,
			Arch:    u.arch,
			URL:     binURL,
			SHA256:  sums[binName],
		},
	}
	// Сжатая копия — только если её сумма есть в подписанном списке.
	if gzSum, ok := sums[binName+".gz"]; ok {
		if gzURL, ok := urlOf(binName + ".gz"); ok {
			m.gzURL, m.gzSHA = gzURL, gzSum
		}
	}
	return m, nil
}

// sameRelease: тот же выпуск (адрес и источник не сравниваются).
func sameRelease(a, b api.Release) bool {
	return a.Version == b.Version && a.Build == b.Build && a.OS == b.OS && a.Arch == b.Arch && a.SHA256 == b.SHA256
}

func (u *updater) Check(ctx context.Context) (*api.Release, error) {
	var last error
	for _, src := range u.sources() {
		m, err := u.signedManifest(ctx, src)
		if err == nil {
			step(ctx, "checking", "Источник выпуска: "+src.title()+".")
			return &m.release, nil
		}
		last = err
		u.sourceFailed(ctx, src, "check", err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

func (u *updater) Fetch(ctx context.Context, r api.Release) (string, error) {
	// Reauthenticate rather than trusting mutable caller-supplied Release fields.
	var last error
	for _, src := range u.sources() {
		m, err := u.signedManifest(ctx, src)
		if err != nil {
			last = err
			u.sourceFailed(ctx, src, "manifest", err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if !sameRelease(m.release, r) {
			last = fail("release", "release changed; check again")
			u.sourceFailed(ctx, src, "manifest", last)
			continue
		}
		if m.gzURL != "" {
			cand, err := u.fetchGz(ctx, m)
			if err == nil {
				return cand, nil
			}
			last = err
			u.sourceFailed(ctx, src, "download-gz", err)
			if ctx.Err() != nil {
				break
			}
			if src.name == srcServer {
				continue // сжатая копия с сервера не удалась — следующий источник (GitHub), не полный exe через канал
			}
		}
		cand, err := u.fetchPlain(ctx, m)
		if err == nil {
			return cand, nil
		}
		last = err
		u.sourceFailed(ctx, src, "download", err)
		if ctx.Err() != nil {
			break
		}
	}
	return "", last
}

const progressEvery = 500 * time.Millisecond

func mib(n int64) string { return fmt.Sprintf("%.1f МиБ", float64(n)/(1<<20)) }

// progressReader сообщает о ходе скачивания по мере чтения: каждые 10% (или каждые 2 МиБ, если размер неизвестен).
type progressReader struct {
	r     io.Reader
	ctx   context.Context
	total int64
	n     int64
	mark  int64
	last  time.Time // время последней отправки байтов (не чаще 2 раз/с)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if n > 0 || err == io.EOF {
		if now := time.Now(); err == io.EOF || now.Sub(p.last) >= progressEvery {
			p.last = now
			stepBytes(p.ctx, p.n, p.total)
		}
	}
	if p.total > 0 {
		if pct := p.n * 10 / p.total; pct > p.mark {
			p.mark = pct
			step(p.ctx, "downloading", fmt.Sprintf("Скачано %d%% (%s из %s)", pct*10, mib(p.n), mib(p.total)))
		}
	} else if blk := p.n / (2 << 20); blk > p.mark {
		p.mark = blk
		step(p.ctx, "downloading", "Скачано "+mib(p.n))
	}
	return n, err
}
