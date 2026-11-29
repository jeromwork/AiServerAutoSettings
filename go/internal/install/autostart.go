package install

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"remoteagents/internal/api"
	"remoteagents/internal/cleanup"
	"remoteagents/internal/platform"
	"remoteagents/internal/supervise"
)

// Автозапуск по родной концепции ОС: Windows — задача Планировщика «при входе» с наивысшими правами;
// Linux — systemd system unit; macOS — launchd LaunchDaemon. Включён по умолчанию; выключатель на странице
// («Запускать при входе») хранится в state/autostart.pref и сильнее конфига «autostart: true», а конфиг
// «autostart: false» выключает.

// Action — решение по автозапуску.
type Action int

const (
	ActNothing Action = iota
	ActCreate
	ActUpdate
	ActRemove
)

func (a Action) String() string {
	return [...]string{"nothing", "create", "update", "remove"}[a]
}

// Decide — что сделать: want — нужен ли автозапуск; exists — зарегистрирован ли; current — записанное
// содержимое задания (пусто, если неизвестно); desired — нужное содержимое.
func Decide(want, exists bool, current, desired string) Action {
	switch {
	case !want && exists:
		return ActRemove
	case !want:
		return ActNothing
	case !exists:
		return ActCreate
	case current != desired:
		return ActUpdate
	}
	return ActNothing
}

const prefFile = "autostart.pref"

// Wanted — включён ли автозапуск (по умолчанию да).
func Wanted(p api.Paths) bool {
	b, err := os.ReadFile(filepath.Join(p.State, prefFile))
	return err != nil || strings.TrimSpace(string(b)) != "off"
}

// SetPref записывает выбор владельца.
func SetPref(p api.Paths, on bool) error {
	v := "on"
	if !on {
		v = "off"
	}
	if err := os.MkdirAll(p.State, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.State, prefFile), []byte(v+"\n"), 0600)
}

// sysOps — обращения к ОС (подменяются в тестах).
type sysOps struct {
	run    func(argv []string) error
	canReg func() bool
	out    func(argv []string) (string, error) // вывод команды; nil — сверка с ОС недоступна
}

func realOps() sysOps {
	return sysOps{
		run: func(argv []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput(); err != nil { // #nosec G204 -- argv из spec платформы.
				return fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		canReg: canRegister,
		out: func(argv []string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			b, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output() // #nosec G204 -- argv из spec платформы.
			return string(b), err
		},
	}
}

// specBytes — как файл лежит на диске: XML Планировщика в UTF-16LE с BOM, остальное как есть.
func specBytes(spec api.AutostartSpec) []byte {
	if spec.Kind == "schtasks" {
		return platform.EncodeUTF16LE(spec.Content)
	}
	return []byte(spec.Content)
}

func exists(ops sysOps, spec api.AutostartSpec) bool {
	if len(spec.Query) > 0 {
		return ops.run(spec.Query) == nil
	}
	_, err := os.Stat(spec.Path)
	return err == nil
}

// reconcile приводит автозапуск к желаемому; возвращает событие для журнала.
func reconcile(ops sysOps, spec api.AutostartSpec, want bool, before func(Action) error) (Action, error) {
	cur, _ := os.ReadFile(spec.Path)
	data := specBytes(spec)
	ex := exists(ops, spec)
	act := Decide(want, ex, string(cur), string(data))
	// Задача с нашим именем есть и файл-запись совпал, но реальное содержимое в ОС другое (создана вручную/старым
	// установщиком/правилась): заменить.
	if act == ActNothing && want && ex && len(spec.Export) > 0 && spec.Matches != nil && ops.out != nil {
		if out, err := ops.out(spec.Export); err != nil || !spec.Matches(out) {
			act = ActUpdate
		}
	}
	if want && ops.canReg() {
		for _, argv := range spec.Stale { // старые имена задач — мимо нашего учёта; не ошибка, если их нет
			_ = ops.run(argv)
		}
	}
	if act != ActNothing && before != nil {
		if err := before(act); err != nil {
			return act, err
		}
	}
	switch act {
	case ActCreate, ActUpdate:
		if !ops.canReg() {
			return act, fmt.Errorf("нужны права администратора/root для автозапуска")
		}
		if err := os.MkdirAll(filepath.Dir(spec.Path), 0755); err != nil {
			return act, err
		}
		if err := os.WriteFile(spec.Path, data, 0644); err != nil { // #nosec G306 -- unit/plist/xml не секретны.
			return act, err
		}
		if len(spec.Reload) > 0 {
			if err := ops.run(spec.Reload); err != nil {
				return act, err
			}
		}
		return act, ops.run(spec.Install)
	case ActRemove:
		if !ops.canReg() {
			return act, fmt.Errorf("нужны права администратора/root для снятия автозапуска")
		}
		_ = ops.run(spec.Disable) // уже снят/нет — не ошибка; процесс не останавливаем (мог запуститься самим автозапуском)
		err := os.Remove(spec.Path)
		if os.IsNotExist(err) {
			err = nil
		}
		if len(spec.Query) > 0 { // Windows: задачу удаляем совсем, файл XML — только запись.
			if e := ops.run(spec.Remove); e != nil && err == nil {
				err = e
			}
		} else if len(spec.Reload) > 0 {
			_ = ops.run(spec.Reload)
		}
		return act, err
	}
	return act, nil
}

func specFor(p api.Paths, tr *cleanup.Cleaner) api.AutostartSpec {
	return platform.Current().Autostart(supervise.InstalledPath(p), p.Home, tr.Instance()[:8])
}

// syncAutostart — Ensure/SetAutostart: привести к Wanted(p). Метка Keep в трассе — снимается только удалением.
func syncAutostart(p api.Paths, log api.Logger, want bool, ops sysOps) error {
	tr, err := cleanup.New(p, log, platform.Current())
	if err != nil {
		return err
	}
	perm := supervise.InstalledPath(p)
	if want {
		if _, err := os.Stat(perm); err != nil {
			return fmt.Errorf("постоянного exe нет: %s", perm)
		}
	}
	spec := specFor(p, tr)
	before := func(act Action) error {
		if act == ActRemove {
			return nil
		}
		return tr.Intent(api.Trace{Kind: "autostart", ID: "autostart", Owner: "install", Instance: tr.Instance(), Keep: true,
			Data: map[string]string{"path": spec.Path, "kind": spec.Kind}})
	}
	act, err := reconcile(ops, spec, want, before)
	if act != ActNothing {
		log.Info("install: автозапуск", "action", act.String(), "kind", spec.Kind, "path", spec.Path, "err", fmt.Sprint(err))
	}
	if err != nil {
		return err
	}
	switch act {
	case ActCreate, ActUpdate:
		return tr.Applied("autostart", "autostart", map[string]string{"path": spec.Path, "kind": spec.Kind}, nil)
	case ActRemove:
		_ = tr.Done("autostart", "autostart") // метки могло не быть — не ошибка
	}
	return nil
}

// SetAutostart — переключатель «Запускать при входе»: запомнить выбор и применить сразу.
func SetAutostart(p api.Paths, log api.Logger, on bool) error {
	if err := SetPref(p, on); err != nil {
		return err
	}
	return syncAutostart(p, log, on, realOps())
}
