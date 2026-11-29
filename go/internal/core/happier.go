package core

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/config"
)

const (
	defaultHappierPort = 47831
	happierHealthWait  = 3 * time.Second
	happierPendingFile = "happier-open.pending" // в State: «после применения конфига Happier ещё не открывали»
)

var (
	errHappierOff  = errors.New("Happier не настроен в конфиге")
	errHappierDown = errors.New("Happier на сервере не отвечает")
)

// BuildHappierURL — единственное место, где собирается адрес Happier: всегда 127.0.0.1 (у localhost и 127.0.0.1 разное
// хранилище браузера), с ключом входа во фрагменте (фрагмент не уходит по сети). Результат с ключом нельзя писать в журнал.
func BuildHappierURL(port int, key string) string {
	if port <= 0 {
		port = defaultHappierPort
	}
	u := "http://127.0.0.1:" + strconv.Itoa(port) + "/"
	if key != "" {
		u += "#ra-login=" + key
	}
	return u
}

// happierHealth — GET base/_remoteagents/health: без прокси и перенаправлений, JSON {"ok": true}.
func happierHealth(ctx context.Context, base string) error {
	ctx, cancel := context.WithTimeout(ctx, happierHealthWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_remoteagents/health", nil)
	if err != nil {
		return errHappierDown
	}
	cl := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: happierHealthWait}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := cl.Do(req)
	if err != nil {
		return errHappierDown
	}
	defer resp.Body.Close()
	var m struct {
		OK bool `json:"ok"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4096)).Decode(&m) != nil || !m.OK {
		return errHappierDown
	}
	return nil
}

func (c *core) happierConf() (port int, key string, err error) {
	if c.cfg == nil || c.cfg.Happier.LocalWeb == nil || !c.cfg.Happier.LocalWeb.Enabled {
		return 0, "", errHappierOff
	}
	port = c.cfg.Happier.LocalWeb.Port
	if n := c.cfg.Happier.KeySecret; n != "" {
		key, _ = config.HappierKeyFrom(c.cfg.Paths.Secrets[n])
	}
	return port, key, nil
}

// HappierURL — адрес для открытия: сначала проверка, что Happier отвечает; нет — тревога и ошибка без адреса.
func (c *core) HappierURL() (string, error) {
	port, key, err := c.happierConf()
	if err != nil {
		return "", err
	}
	if port <= 0 {
		port = defaultHappierPort
	}
	ctx := c.runCtx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := happierHealth(ctx, "http://127.0.0.1:"+strconv.Itoa(port)); err != nil {
		c.alertSet(AlertHappierDown, AlertWarn, err.Error())
		return "", err
	}
	c.alertClear(AlertHappierDown)
	return BuildHappierURL(port, key), nil
}

func (c *core) pendingPath() string { return filepath.Join(c.p.State, happierPendingFile) }

// markHappierOpen — после успешного применения конфига Happier нужно открыть один раз (после перезапуска, когда связь поднята).
func (c *core) markHappierOpen() {
	_ = os.WriteFile(c.pendingPath(), []byte("1\n"), 0o600)
}

var happierOnceMu sync.Mutex

// HappierOpenOnce отдаёт адрес один раз на применение конфига. Нет Happier в конфиге — флаг снимается;
// не отвечает — флаг остаётся до следующей попытки (канал снова поднялся).
func (c *core) HappierOpenOnce() (string, bool) {
	happierOnceMu.Lock()
	defer happierOnceMu.Unlock()
	if _, err := os.Stat(c.pendingPath()); err != nil {
		return "", false
	}
	u, err := c.HappierURL()
	if err != nil {
		if errors.Is(err, errHappierOff) {
			_ = os.Remove(c.pendingPath())
		}
		return "", false
	}
	_ = os.Remove(c.pendingPath())
	return u, true
}

var _ api.Actions = (*core)(nil)
