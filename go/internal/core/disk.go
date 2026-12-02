package core

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"

	"remoteagents/internal/api"
	"remoteagents/internal/disk"
	"remoteagents/internal/disk/explorer"
	"remoteagents/internal/singbox"
)

func (c *core) getDisk() *disk.Engine {
	c.compMu.RLock()
	defer c.compMu.RUnlock()
	return c.dsk
}

// startDisk — шаг 9: Диск поверх канала (не в Safe и не без канала).
func (c *core) startDisk(ctx context.Context) {
	ch := c.getCh()
	if ch == nil || c.f.Mode.Safe {
		return
	}
	var top int
	var raw struct {
		SyncPort int `json:"syncPort"`
	}
	if json.Unmarshal(c.cfg.Raw, &raw) == nil {
		top = raw.SyncPort
	}
	dcfg, err := disk.ParseConfig(c.cfg.Disk, top)
	if err != nil {
		c.log.Error("core: disk-config", "err", err.Error())
		return
	}
	// Состояние Диска по серверу: чужой Диск (другой sid) не трогаем, этот живёт в servers/<sid> и в папке base-<имя>.
	dcfg = disk.Resolve(dcfg, c.p.Home, api.ServerIDOf(c.cfg), c.cfg.Name, c.cfg.Paths.Channel)
	if dcfg.SID != "" && dcfg.Base != "" {
		if err := disk.ClaimFolder(disk.BaseDir(dcfg.Base), dcfg.SID); err != nil {
			c.log.Warn("core: disk-folder", "err", err.Error())
		}
	}
	go func() {
		bin, err := singbox.InstallSyncthing(ctx, c.p, c.log, c.clean)
		if err != nil {
			c.log.Warn("core: disk-binary", "err", err.Error())
			c.launchDisk(ctx, dcfg, "", nil, err.Error())
			return
		}
		c.launchDisk(ctx, dcfg, bin, singbox.DiskBinArgs(runtime.GOOS), "")
	}()
}

func (c *core) launchDisk(ctx context.Context, dcfg disk.Config, bin string, args []string, why string) {
	ch := c.getCh()
	if ch == nil {
		return
	}
	var ctl *explorer.Controller
	if bin != "" {
		ctl = c.startExplorer(ctx, dcfg)
	}
	eng := disk.New(disk.Deps{
		Cfg: dcfg, Channel: ch, ChannelJSON: c.cfg.Paths.Channel, Procs: c.pr, Log: c.log, Paths: c.p,
		Bin: bin, BinArgs: args, BinWhy: why,
		OnState: func(s disk.Snapshot) {
			if ctl != nil && s.State == disk.StateRunning {
				ctl.Wake()
			}
			c.publish("disk", s.Map())
			c.publishStatus()
		},
	})
	dir := dcfg.Base
	if dir == "" {
		dir = dcfg.Home
	}
	c.compMu.Lock()
	c.dsk, c.diskDir = eng, dir
	c.compMu.Unlock()
	if err := eng.Start(ctx); err != nil {
		c.log.Error("core: disk-start", "err", err.Error())
	}
}

// DiskOpen открывает папку Диска в Проводнике (создаёт, если ещё нет).
func (c *core) DiskOpen() error {
	c.compMu.RLock()
	dir := c.diskDir
	c.compMu.RUnlock()
	if dir == "" {
		return api.ErrNotSupported
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", dir)
	case "darwin":
		cmd = exec.Command("open", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // Проводник не наш процесс; explorer.exe часто выходит с кодом 1 — это норма
	return nil
}
