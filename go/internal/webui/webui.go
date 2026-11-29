package webui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"remoteagents/internal/api"
)

// configCallTimeout — потолок для проверки/применения/возврата конфига (KDF пароля + запись + блокировки).
const configCallTimeout = 45 * time.Second

//go:embed static/index.html
var embeddedIndexHTML []byte

type UI struct {
	act       api.Actions
	log       api.Logger
	devAssets string
	token     string
	port      int
	url       string

	mu        sync.Mutex
	listener  net.Listener
	srv       *http.Server
	started   bool
	stopWatch func() bool
	stopped   bool
	hub       *hub
	snap      func() map[string]any
	done      chan struct{}
}

func (u *UI) Name() string { return "webui" }

func (u *UI) URL() string { return u.url }

func (u *UI) Status() map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	return map[string]any{
		"url":     u.url,
		"port":    u.port,
		"started": u.started,
		"stopped": u.stopped,
	}
}

// Prev — адрес и токен прошлого запуска: страница после перезапуска ядра остаётся на том же порту с тем же токеном.
type Prev struct {
	Port  int
	Token string
}

func (u *UI) Token() string { return u.token }
func (u *UI) Port() int     { return u.port }

func New(act api.Actions, log api.Logger, devAssets string, prev ...Prev) (*UI, error) {
	if act == nil {
		return nil, errors.New("webui: invalid-args: act is required")
	}
	if log == nil {
		return nil, errors.New("webui: invalid-args: log is required")
	}

	tokBytes := make([]byte, 24)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, fmt.Errorf("webui: token-gen-failed: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(tokBytes)
	var pv Prev
	if len(prev) > 0 {
		pv = prev[0]
	}

	lc := net.ListenConfig{}
	var l net.Listener
	var err error
	if pv.Port >= 1024 && pv.Port <= 65535 {
		l, err = lc.Listen(context.Background(), "tcp", fmt.Sprintf("127.0.0.1:%d", pv.Port))
		if err == nil && len(pv.Token) >= 16 {
			token = pv.Token
		}
	}
	if l == nil {
		l, err = lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	}
	if err != nil {
		return nil, fmt.Errorf("webui: bind-failed: %w", err)
	}
	log.Secret(token)
	tcpAddr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		_ = l.Close()
		return nil, errors.New("webui: bind-failed: non-tcp address")
	}

	u := &UI{
		act:       act,
		log:       log,
		devAssets: devAssets,
		token:     token,
		port:      tcpAddr.Port,
		url:       fmt.Sprintf("http://127.0.0.1:%d/?t=%s", tcpAddr.Port, token),
		listener:  l,
		hub:       newHub(),
		done:      make(chan struct{}),
	}

	mux := http.NewServeMux()
	u.registerHandlers(mux)

	u.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	return u, nil
}

func (u *UI) Start(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.stopped {
		return errors.New("webui: already-stopped: cannot start")
	}
	if u.started {
		return nil
	}
	if u.listener == nil {
		return errors.New("webui: no-listener: listener is nil")
	}
	if err := ctx.Err(); err != nil {
		_ = u.listener.Close()
		u.stopped = true
		return fmt.Errorf("webui: start-canceled: %w", err)
	}
	u.started = true
	u.stopWatch = context.AfterFunc(ctx, func() {
		// Serve may not have registered the listener with the server yet.
		// Мягко: ответ на «Применить» (он сам вызывает остановку ядра) должен успеть дойти до страницы.
		u.shutdownSoon()
	})

	go func() {
		if err := u.srv.Serve(u.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			u.log.Error("webui: serve-error", "err", err)
		}
	}()
	return nil
}

func (u *UI) shutdownSoon() {
	u.closeDone()
	_ = u.listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := u.srv.Shutdown(ctx); err != nil {
		_ = u.srv.Close()
	}
}

func (u *UI) closeDone() {
	select {
	case <-u.done:
	default:
		close(u.done)
	}
}

func (u *UI) Stop(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.stopped {
		return nil
	}
	u.stopped = true

	if u.srv == nil {
		return nil
	}

	if u.stopWatch != nil {
		u.stopWatch()
	}
	u.closeDone()
	// Close the reserved socket even when Start was never called.
	if !u.started {
		_ = u.listener.Close()
		return nil
	}
	if err := u.srv.Shutdown(ctx); err != nil {
		_ = u.srv.Close()
		return fmt.Errorf("webui: stop-failed: %w", err)
	}
	return nil
}

func (u *UI) registerHandlers(mux *http.ServeMux) {
	mux.HandleFunc("/", u.handleIndex)
	mux.HandleFunc("/state", u.handleState)
	mux.HandleFunc("/api/status", u.handleState)
	mux.HandleFunc("/api/update", u.handleUpdate)
	mux.HandleFunc("/update", u.handleUpdate)
	mux.HandleFunc("/api/rollback", u.handleRollback)
	mux.HandleFunc("/api/log/tail", u.handleLogTail)
	mux.HandleFunc("/api/log/zip", u.handleLogZip)
	mux.HandleFunc("/api/log/send", u.handleLogSend)
	mux.HandleFunc("/api/check", u.handleCheck)
	mux.HandleFunc("/check", u.handleCheck)
	mux.HandleFunc("/api/happier", u.handleHappier)
	mux.HandleFunc("/api/control", u.handleControl)
	mux.HandleFunc("/api/autostart", u.handleAutostart)
	mux.HandleFunc("/control", u.handleControl)
	mux.HandleFunc("/api/config/check", u.handleConfigCheck)
	mux.HandleFunc("/api/config/apply", u.handleConfigApply)
	mux.HandleFunc("/config", u.handleConfigApply)
	mux.HandleFunc("/api/config/revert", u.handleConfigRevert)
	mux.HandleFunc("/api/config", u.handleConfigExport)
	mux.HandleFunc("/api/vpn", u.handleVPN)
	mux.HandleFunc("/api/vpn/check", u.handleVPNCheck)
	mux.HandleFunc("/api/vpn/lock", u.handleVPNLock)
	mux.HandleFunc("/api/vpn/dns", u.handleVPNDNS)
	mux.HandleFunc("/api/vpn/off", u.handleVPNOff)
	mux.HandleFunc("/api/disk/open", u.handleDiskOpen)
	mux.HandleFunc("/revert", u.handleConfigRevert)
	mux.HandleFunc("/api/events", u.handleEvents)
	mux.HandleFunc("/api/restart", u.handleRestart)
	mux.HandleFunc("/api/pause", u.handlePause)
	mux.HandleFunc("/api/fault", u.handleFault)
	mux.HandleFunc("/api/disk/shell", u.handleDiskShell)
	mux.HandleFunc("/api/exit", u.handleExit)
	mux.HandleFunc("/exit", u.handleExit)
}

func (u *UI) checkAuth(w http.ResponseWriter, req *http.Request) bool {
	expectedHost := fmt.Sprintf("127.0.0.1:%d", u.port)
	if req.Host != expectedHost {
		http.Error(w, "Доступ закрыт", http.StatusForbidden)
		return false
	}

	tok := req.URL.Query().Get("t")
	if tok == "" {
		tok = req.Header.Get("X-Token")
	}
	if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(u.token)) != 1 {
		http.Error(w, "Доступ закрыт", http.StatusForbidden)
		return false
	}
	return true
}

func replyJSON(w http.ResponseWriter, code int, obj any) {
	data, err := json.Marshal(obj)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(code)
	_, _ = w.Write(data)
}

func (u *UI) handleIndex(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/" {
		http.NotFound(w, req)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}

	raw := embeddedIndexHTML
	if u.devAssets != "" {
		p := filepath.Join(u.devAssets, "index.html")
		data, err := os.ReadFile(p)
		if err != nil {
			http.Error(w, "webui: assets-unavailable: cannot read index.html", http.StatusInternalServerError)
			return
		}
		raw = data
	}

	rendered := bytes.ReplaceAll(raw, []byte("__T__"), []byte(html.EscapeString(u.token)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rendered)
}

func (u *UI) handleState(w http.ResponseWriter, req *http.Request) {
	if !u.checkAuth(w, req) {
		return
	}
	st := u.act.Status()
	if st == nil {
		st = map[string]any{}
	}
	replyJSON(w, http.StatusOK, st)
}

func (u *UI) handleUpdate(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	// Загрузка и проверка кандидата идут дольше запроса: работа в фоне, ход и итог приходят событиями "update" (SSE).
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 15*time.Minute)
		defer cancel()
		_ = u.act.UpdateNow(ctx)
	}()
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// handleRollback — «Вернуть прежнюю версию»: сторож переключает слот и конфиг на предыдущую рабочую версию.
func (u *UI) handleRollback(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if err := u.act.Rollback(context.WithoutCancel(req.Context()), "manual rollback from the page"); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (u *UI) handleLogTail(w http.ResponseWriter, req *http.Request) {
	if !u.checkAuth(w, req) {
		return
	}
	n := 100
	if nStr := req.URL.Query().Get("n"); nStr != "" {
		if parsed, err := strconv.Atoi(nStr); err == nil && parsed > 0 {
			n = min(parsed, 10000)
		}
	}
	lines := u.act.LogTail(n)
	if lines == nil {
		lines = []string{}
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "lines": lines})
}

func (u *UI) handleLogZip(w http.ResponseWriter, req *http.Request) {
	if !u.checkAuth(w, req) {
		return
	}
	var archive bytes.Buffer
	if err := u.act.LogZip(&archive); err != nil {
		u.log.Error("webui: logzip-failed", "err", err)
		replyJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=logs.zip")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(archive.Bytes())
}

func (u *UI) handleLogSend(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if err := u.act.LogSend(req.Context()); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (u *UI) handleCheck(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	items, err := u.act.Leftovers(req.Context())
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "items": []string{}})
		return
	}
	if items == nil {
		items = []string{}
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "items": items})
}

func (u *UI) handleHappier(w http.ResponseWriter, req *http.Request) {
	if !u.checkAuth(w, req) {
		return
	}
	if req.URL.Query().Get("once") == "1" { // трей: открыть Happier один раз после применения конфига
		hURL, ok := u.act.HappierOpenOnce()
		replyJSON(w, http.StatusOK, map[string]any{"ok": ok, "url": hURL})
		return
	}
	hURL, err := u.act.HappierURL()
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "url": hURL})
}

func (u *UI) handleControl(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	onVal := req.PostFormValue("on")
	on := onVal == "1" || strings.EqualFold(onVal, "true")
	if err := u.act.SetControl(on); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "control": on})
}

// handleAutostart — POST /api/autostart on=1|0: «Запускать при входе» (задача Планировщика/systemd/launchd).
func (u *UI) handleAutostart(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	on := req.PostFormValue("on")
	if on != "0" && on != "1" {
		replyJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "on должен быть 0 или 1"})
		return
	}
	if err := callTimeout(configCallTimeout, "смена «Запускать при входе»", func() error { return u.act.SetAutostart(on == "1") }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "autostart": on == "1"})
}

func (u *UI) handleConfigCheck(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	text := req.PostFormValue("text")
	pw := req.PostFormValue("password")
	u.log.Secret(pw)
	if err := callTimeout(configCallTimeout, "проверка конфига", func() error { return u.act.ConfigCheck([]byte(text), pw) }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (u *UI) handleConfigApply(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	text := req.PostFormValue("text")
	pw := req.PostFormValue("password")
	u.log.Secret(pw)
	ctx := context.WithoutCancel(req.Context())
	if err := callTimeout(configCallTimeout, "применение конфига", func() error { return u.act.ConfigApply(ctx, []byte(text), pw) }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleConfigExport — GET /api/config: сохранённый конфиг как есть (с ключами, без пароля); тот же токен.
func (u *UI) handleConfigExport(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	b, err := u.act.ConfigExport()
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// handleVPN — POST /api/vpn mode=off|auto|only: меняет vpn.mode в сохранённом конфиге и применяет его.
func (u *UI) handleVPN(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	mode := req.PostFormValue("mode")
	if mode != "off" && mode != "auto" && mode != "only" {
		replyJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "режим должен быть off, auto или only"})
		return
	}
	ctx := context.WithoutCancel(req.Context())
	if err := callTimeout(configCallTimeout, "смена режима VPN", func() error { return u.act.ConfigSetVPN(ctx, mode) }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleVPNLock — POST /api/vpn/lock on=1|0: галочка «выход только через наш адрес» (vpn.lockExit в сохранённом конфиге).
func (u *UI) handleVPNLock(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	on := req.PostFormValue("on")
	if on != "0" && on != "1" {
		replyJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "on должен быть 0 или 1"})
		return
	}
	ctx := context.WithoutCancel(req.Context())
	if err := callTimeout(configCallTimeout, "смена галочки «выход только через наш адрес»", func() error { return u.act.ConfigSetVPNLock(ctx, on == "1") }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleVPNDNS — POST /api/vpn/dns on=1|0: галочка «DNS через наш сервер» (vpn.dnsViaServer в сохранённом конфиге).
func (u *UI) handleVPNDNS(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	on := req.PostFormValue("on")
	if on != "0" && on != "1" {
		replyJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "on должен быть 0 или 1"})
		return
	}
	ctx := context.WithoutCancel(req.Context())
	if err := callTimeout(configCallTimeout, "смена галочки «DNS через наш сервер»", func() error { return u.act.ConfigSetVPNDNS(ctx, on == "1") }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleVPNOff — POST /api/vpn/off: выключить VPN сразу, на ходу (без перезапуска программы; режим off затем сохраняется в конфиг). Работает и в состоянии «перекрыт».
// Быстрый путь для трея; если не ответил — трей просит сторожа убить ядро.
func (u *UI) handleVPNOff(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if err := callTimeout(10*time.Second, "выключение VPN", func() error { return u.act.VPN("off") }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleDiskOpen — POST /api/disk/open: открыть папку Диска в Проводнике (кнопка страницы и пункт трея).
func (u *UI) handleDiskOpen(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if err := u.act.DiskOpen(); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleVPNCheck — POST /api/vpn/check: проверка внешнего адреса выхода сейчас (кнопка «Проверить»).
func (u *UI) handleVPNCheck(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	ctx := context.WithoutCancel(req.Context())
	var st map[string]any
	if err := callTimeout(20*time.Second, "проверка выхода", func() (e error) { st, e = u.act.CheckExit(ctx); return }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "vpn": st})
}

func (u *UI) handleConfigRevert(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	ctx := context.WithoutCancel(req.Context())
	if err := callTimeout(configCallTimeout, "возврат конфига", func() error { return u.act.ConfigRevert(ctx) }); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": []string{err.Error()}})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRestart — перезапуск ядра (после `remoteagents config apply/revert` из консоли).
func (u *UI) handleRestart(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if err := u.act.Restart(context.WithoutCancel(req.Context())); err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePause — POST /api/pause on=1 (пауза) | on=0 (продолжить); та же авторизация, что у остальных действий.
func (u *UI) handlePause(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	onVal := req.PostFormValue("on")
	on := onVal == "1" || strings.EqualFold(onVal, "true")
	ctx := context.WithoutCancel(req.Context())
	var err error
	if on {
		err = u.act.Pause(ctx)
	} else {
		err = u.act.Resume(ctx)
	}
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "paused": on})
}

func (u *UI) handleExit(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := u.act.Exit(ctx); err != nil {
			u.log.Error("webui: exit-failed", "err", err)
		}
	}(context.WithoutCancel(req.Context()))
}

func parseForm(w http.ResponseWriter, req *http.Request) bool {
	req.Body = http.MaxBytesReader(w, req.Body, 2<<20)
	if err := req.ParseForm(); err != nil {
		replyJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "webui: invalid-form: invalid or oversized form"})
		return false
	}
	return true
}

// DiskShell — необязательная возможность действий: команды меню Проводника Диска.
type DiskShell interface {
	DiskShell(ctx context.Context, cmd, path string) (string, error)
}

// handleDiskShell — POST /api/disk/shell cmd=<download|sync|keep-server|add> path=<папка>; её вызывает
// `remoteagents disk-shell`. Та же авторизация, что у остальных действий.
func (u *UI) handleDiskShell(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	ds, ok := u.act.(DiskShell)
	if !ok {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "Диск не поддерживается"})
		return
	}
	msg, err := ds.DiskShell(req.Context(), req.PostFormValue("cmd"), req.PostFormValue("path"))
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// handleFault — POST /api/fault target=<цель> op=on|off|list: отладочная имитация отказов (E6); нужна поддержка в Actions (ядро).
func (u *UI) handleFault(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !u.checkAuth(w, req) {
		return
	}
	if !parseForm(w, req) {
		return
	}
	fa, ok := u.act.(interface {
		FaultFor(ctx context.Context, target, op string, dur time.Duration) ([]string, error)
	})
	if !ok {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "not-supported"})
		return
	}
	var dur time.Duration
	if v := req.PostFormValue("for"); v != "" {
		d, perr := time.ParseDuration(v)
		if perr != nil || d <= 0 {
			replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "--for: ожидалась положительная длительность (30s, 2m)"})
			return
		}
		dur = d
	}
	list, err := fa.FaultFor(context.WithoutCancel(req.Context()), req.PostFormValue("target"), req.PostFormValue("op"), dur)
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "faults": list})
}
