package journal

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Постоянный журнал ошибок: <Logs>/errors.log — «время подсистема текст», дописывается (не очищается при перезапуске,
// --reset и обновлении), ротация по размеру: errors.log, errors.log.1 … errors.log.(keep-1).
const (
	errLogName  = "errors.log"
	errMaxBytes = 2 * 1024 * 1024
	errKeep     = 5
)

type errLog struct {
	mu       sync.Mutex
	dir      string
	max      int64
	keep     int
	size     int64
	sizeInit bool
}

var (
	errLogsMu sync.Mutex
	errLogs   = map[string]*errLog{}
)

func errLogFor(dir string) *errLog {
	errLogsMu.Lock()
	defer errLogsMu.Unlock()
	l := errLogs[dir]
	if l == nil {
		l = &errLog{dir: dir, max: errMaxBytes, keep: errKeep}
		errLogs[dir] = l
	}
	return l
}

// AppendError — запись в errors.log каталога dir (логов). Текст маскируется общим маскировщиком секретов.
// Ошибки записи глотаются: журнал ошибок не должен ронять работу.
func AppendError(dir, subsystem, text string) {
	if dir == "" {
		return
	}
	errLogFor(dir).write(subsystem, text)
}

func (l *errLog) path(n int) string {
	if n == 0 {
		return filepath.Join(l.dir, errLogName)
	}
	return filepath.Join(l.dir, fmt.Sprintf("%s.%d", errLogName, n))
}

func (l *errLog) write(subsystem, text string) {
	text = strings.NewReplacer("\r", " ", "\n", " ").Replace(MaskString(text))
	if len(text) > 2000 {
		text = text[:2000] + "…"
	}
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("2006-01-02T15:04:05.000-07:00"), MaskString(subsystem), text)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.dir, 0750); err != nil {
		return
	}
	if !l.sizeInit {
		if fi, err := os.Stat(l.path(0)); err == nil {
			l.size = fi.Size()
		}
		l.sizeInit = true
	}
	if l.size > 0 && l.size+int64(len(line)) > l.max {
		l.rotateLocked()
	}
	f, err := os.OpenFile(l.path(0), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	n, _ := f.WriteString(line)
	_ = f.Close()
	l.size += int64(n)
}

func (l *errLog) rotateLocked() {
	_ = os.Remove(l.path(l.keep - 1))
	for i := l.keep - 2; i >= 0; i-- {
		_ = os.Rename(l.path(i), l.path(i+1))
	}
	l.size = 0
}

var levelLine = regexp.MustCompile(`\b(ERROR|FATAL|PANIC|WARN|WARNING)\b`)

// mirrorError — запись журнала, подходящая под ошибку/предупреждение, дублируется в errors.log.
func mirrorError(dir, src, ev string, data any, why string) {
	m, _ := data.(map[string]any)
	lvl, _ := m["level"].(string)
	if lvl != "warn" && lvl != "error" {
		line, _ := m["line"].(string)
		if ev != "line" || !levelLine.MatchString(line) {
			return
		}
		AppendError(dir, src, line)
		return
	}
	var sb strings.Builder
	sb.WriteString(ev)
	keys := make([]string, 0, len(m))
	for k := range m {
		if k != "level" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, " %s=%v", k, m[k])
	}
	if why != "" {
		sb.WriteString(" why=" + why)
	}
	AppendError(dir, src+"/"+lvl, sb.String())
}
