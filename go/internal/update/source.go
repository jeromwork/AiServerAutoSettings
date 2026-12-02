package update

import (
	"compress/gzip"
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
	"strconv"
	"strings"
	"time"
)

const (
	srcServer = "server"
	srcGitHub = "github"
	// gzTries — сколько раз продолжаем докачку сжатого файла после обрыва (с места обрыва, Range).
	gzTries = 5
)

// source — откуда берём выпуск: наш сервер через канал (первым) или GitHub (запасной).
type source struct {
	name   string
	client *http.Client
}

func (s *source) title() string {
	if s.name == srcServer {
		return "наш сервер (через канал)"
	}
	return "GitHub"
}

// sources: сервер — только если настроен и канал up; GitHub — всегда.
func (u *updater) sources() []*source {
	var out []*source
	if u.srvHTTP != nil {
		if u.o.Server.Ready == nil || u.o.Server.Ready() {
			out = append(out, &source{name: srcServer, client: u.srvHTTP})
		}
	}
	return append(out, &source{name: srcGitHub, client: u.client})
}

func (u *updater) logEv(level, event string, kv ...any) {
	if u.log == nil {
		return
	}
	switch level {
	case "error":
		u.log.Error(event, kv...)
	case "warn":
		u.log.Warn(event, kv...)
	default:
		u.log.Info(event, kv...)
	}
}

// sourceFailed: причина отказа источника — в журнал страницы, errors.log (Error) и переход на запасной.
func (u *updater) sourceFailed(ctx context.Context, src *source, stage string, err error) {
	level := "error"
	if errors.Is(err, errSourceUnavailable) {
		level = "info" // нет ответа/файла/не тот тип: источник просто недоступен, это не поломка
	}
	u.logEv(level, "update.source-failed", "source", src.name, "stage", stage, "err", err.Error())
	if src.name == srcServer {
		step(ctx, "checking", "Наш сервер не подошёл ("+stage+": "+err.Error()+"); перехожу на GitHub.")
	}
}

// getVia: GET источника; from>0 — докачка (Range). Принимаются 200 и 206; 416 — errRangeNotSatisfiable.
func (u *updater) getVia(ctx context.Context, src *source, address string, from int64) (*http.Response, error) {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, fail("url", "invalid asset URL")
	}
	if src.name == srcServer {
		if !strings.HasPrefix(address, strings.TrimRight(u.o.Server.Base, "/")+"/") {
			return nil, fail("url", "asset outside server release base")
		}
	} else if strings.HasPrefix(u.o.BaseURL, "https:") && parsed.Scheme != "https" {
		return nil, fail("url", "HTTPS required")
	}
	// Дедлайн простоя (не общий таймаут): нет ни одного байта idle — запрос обрывается, большой файл на медленной сети идёт.
	idle := orDur(u.o.IdleTimeout, 30*time.Second)
	rctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(idle, func() { cancel(errIdle) }) // timer-ok: A дедлайн простоя запроса
	idleErr := func() error {
		return fail("http", fmt.Sprintf("нет данных от %s в течение %.0f с", parsed.Host, idle.Seconds()))
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, address, nil)
	if err != nil {
		timer.Stop()
		cancel(nil)
		return nil, fail("http", "cannot create request")
	}
	req.Header.Set("User-Agent", "remoteagents-v3")
	if src.name == srcGitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	if from > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(from, 10)+"-")
	}
	resp, err := src.client.Do(req)
	if err != nil {
		timer.Stop()
		idled := errors.Is(context.Cause(rctx), errIdle)
		cancel(nil)
		if idled {
			return nil, unavailable(src, idleErr())
		}
		return nil, unavailable(src, fail("http", netErr(parsed.Host, err)))
	}
	release := func() { timer.Stop(); cancel(nil) }
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		release()
		return nil, errRangeNotSatisfiable
	}
	if resp.StatusCode != http.StatusOK && !(from > 0 && resp.StatusCode == http.StatusPartialContent) {
		_ = resp.Body.Close()
		release()
		return nil, unavailable(src, fail("http", fmt.Sprintf("%s ответил статусом %d", parsed.Host, resp.StatusCode)))
	}
	if src.name == srcServer && strings.HasPrefix(strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))), "text/html") {
		_ = resp.Body.Close() // старый сервер на неизвестный путь отдаёт страницу, а не 404
		release()
		return nil, unavailable(src, fail("http", parsed.Host+" вернул страницу вместо файла"))
	}
	timer.Stop() // дальше таймер ведёт idleBody: он идёт только пока ждём байты
	resp.Body = &idleBody{rc: resp.Body, timer: timer, idle: idle, cancel: cancel, rctx: rctx, err: idleErr}
	return resp, nil
}

// errIdle — причина отмены запроса дедлайном простоя.
var errIdle = errors.New("update: idle timeout")

// idleBody: тело ответа с дедлайном простоя — таймер взводится на время ожидания байтов каждого Read.
type idleBody struct {
	rc     io.ReadCloser
	timer  *time.Timer
	idle   time.Duration
	cancel context.CancelCauseFunc
	rctx   context.Context
	err    func() error
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.idle)
	n, err := b.rc.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF && errors.Is(context.Cause(b.rctx), errIdle) {
		err = b.err()
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.timer.Stop()
	err := b.rc.Close()
	b.cancel(nil)
	return err
}

// errSourceUnavailable — наш сервер не ответил/нет файла/вернул страницу: переход на GitHub без ошибки в errors.log.
var errSourceUnavailable = errors.New("source unavailable")

func unavailable(src *source, err error) error {
	if src.name != srcServer {
		return err
	}
	return fmt.Errorf("%w: %w", errSourceUnavailable, err)
}

var errRangeNotSatisfiable = errors.New("update: range not satisfiable")

// fetchPlain: полный (несжатый) exe — как раньше, одним потоком; проверка SHA в ReceiveDev.
func (u *updater) fetchPlain(ctx context.Context, m *manifest) (string, error) {
	r := m.release
	t0 := time.Now()
	step(ctx, "downloading", "Подключаюсь к "+hostOf(r.URL)+" ("+m.src.title()+") за версией "+r.Version+"...")
	resp, err := u.getVia(ctx, m.src, r.URL, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > maxBinary {
		return "", fail("size", "binary exceeds 100 MiB")
	}
	body := &progressReader{r: resp.Body, total: resp.ContentLength, ctx: ctx}
	cand, err := u.ReceiveDev(ctx, body, r.SHA256, r.Version)
	if err == nil {
		step(ctx, "verifying", "Скачано "+mib(body.n)+" без сжатия ("+m.src.title()+") за "+secs(t0)+", контрольная сумма совпала.")
		u.logEv("info", "update.fetched", "source", m.src.name, "bytes", body.n, "gz", false, "sec", secs(t0))
	}
	return cand, err
}

func secs(t0 time.Time) string { return fmt.Sprintf("%.1f с", time.Since(t0).Seconds()) }

// fetchGz: скачать сжатую копию с докачкой, сверить её SHA (из подписанного списка), распаковать и сверить SHA exe.
func (u *updater) fetchGz(ctx context.Context, m *manifest) (string, error) {
	t0 := time.Now()
	step(ctx, "downloading", "Подключаюсь к "+hostOf(m.gzURL)+" ("+m.src.title()+") за версией "+m.release.Version+" (сжатый файл)...")
	part, size, err := u.downloadResumable(ctx, m.src, m.gzURL, m.gzSHA)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(part) }()
	f, err := os.Open(part)
	if err != nil {
		return "", fail("io", "cannot open downloaded file: "+err.Error())
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return "", fail("gzip", "invalid compressed file: "+err.Error())
	}
	defer func() { _ = zr.Close() }()
	cand, err := u.ReceiveDev(ctx, zr, m.release.SHA256, m.release.Version)
	if err != nil {
		return "", err
	}
	step(ctx, "verifying", "Скачано "+mib(size)+" в сжатом виде ("+m.src.title()+") за "+secs(t0)+", распаковано, контрольная сумма совпала.")
	u.logEv("info", "update.fetched", "source", m.src.name, "bytes", size, "gz", true, "sec", secs(t0))
	return cand, nil
}

// downloadResumable качает файл в Tmp/update-<sha>.part; после обрыва продолжает с места (Range), частичный файл
// переживает и повторный вызов. Возвращает путь, когда SHA-256 файла совпал с want. Несовпадение — файл удаляется.
func (u *updater) downloadResumable(ctx context.Context, src *source, address, want string) (string, int64, error) {
	if err := os.MkdirAll(u.p.Tmp, 0o700); err != nil {
		return "", 0, fail("tmp", "cannot create tmp directory: "+err.Error())
	}
	if len(want) < 16 {
		return "", 0, fail("sha256", "invalid sha256")
	}
	part := filepath.Join(u.p.Tmp, "update-"+want[:16]+".gz.part")
	var lastErr error
	for try := 0; try < gzTries; try++ {
		if err := ctx.Err(); err != nil {
			return "", 0, fail("cancelled", err.Error())
		}
		var have int64
		if st, err := os.Stat(part); err == nil {
			have = st.Size()
		}
		if have > maxBinary {
			_ = os.Remove(part)
			have = 0
		}
		if have > 0 {
			step(ctx, "downloading", "Продолжаю с "+mib(have)+" после обрыва...")
		}
		done, err := u.downloadPart(ctx, src, address, part, have)
		if err == nil && done {
			sum, size, herr := hashFile(part)
			if herr != nil {
				return "", 0, fail("io", herr.Error())
			}
			if sum != want {
				_ = os.Remove(part)
				return "", 0, fail("sha256", fmt.Sprintf("compressed checksum mismatch: got %s, want %s", sum, want))
			}
			return part, size, nil
		}
		if err != nil {
			lastErr = err
			if errors.Is(err, errRangeNotSatisfiable) {
				// файл уже целиком (или локальный хвост лишний): сверим сумму, иначе начнём заново
				if sum, size, herr := hashFile(part); herr == nil && sum == want {
					return part, size, nil
				}
				_ = os.Remove(part)
			}
			var perm *permanentErr
			if errors.As(err, &perm) {
				_ = os.Remove(part)
				return "", 0, perm.err
			}
			u.logEv("warn", "update.download-interrupted", "source", src.name, "have", have, "try", try+1, "err", err.Error())
		}
	}
	if lastErr == nil {
		lastErr = fail("http", "download incomplete")
	}
	return "", 0, lastErr
}

type permanentErr struct{ err error }

func (e *permanentErr) Error() string { return e.err.Error() }

// downloadPart: один запрос; дописывает в part. done=true — тело получено до конца.
func (u *updater) downloadPart(ctx context.Context, src *source, address, part string, have int64) (bool, error) {
	resp, err := u.getVia(ctx, src, address, have)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	flags := os.O_WRONLY | os.O_CREATE
	switch {
	case have > 0 && resp.StatusCode == http.StatusPartialContent:
		if !strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(have, 10)+"-") {
			return false, &permanentErr{fail("http", "unexpected Content-Range")}
		}
		flags |= os.O_APPEND
	default: // 200: сервер отдаёт с начала (Range не поддержан или докачки нет)
		flags |= os.O_TRUNC
		have = 0
	}
	total := have + resp.ContentLength
	if resp.ContentLength < 0 {
		total = -1
	}
	if total > maxBinary {
		return false, &permanentErr{fail("size", "binary exceeds 100 MiB")}
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return false, &permanentErr{fail("tmp", "cannot open partial file: "+err.Error())}
	}
	pr := &progressReader{r: &contextReader{ctx: ctx, r: resp.Body}, total: total, n: have, ctx: ctx}
	if total > 0 {
		pr.mark = pr.n * 10 / total
	}
	n, err := io.Copy(f, io.LimitReader(pr, maxBinary+1-have))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if have+n > maxBinary {
		return false, &permanentErr{fail("size", "binary exceeds 100 MiB")}
	}
	if err != nil {
		return false, err // обрыв: часть уже на диске, следующая попытка продолжит
	}
	if total >= 0 && have+n != total {
		return false, io.ErrUnexpectedEOF
	}
	return true, nil
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// ServerReleaseBase — адрес каталога выпуска на сервере: http://<addr>/ra-releases/<тег>.
func ServerReleaseBase(addr, channel string) string {
	return "http://" + addr + "/ra-releases/" + url.PathEscape(channel)
}
