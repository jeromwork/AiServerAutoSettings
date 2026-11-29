//go:build windows

package cleanup

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"remoteagents/internal/wincon"
)

const listDeadTunPS = `$ErrorActionPreference='Stop';
$live=@(Get-NetAdapter -ErrorAction SilentlyContinue | ForEach-Object { $_.InterfaceGuid });
$d=@(Get-PnpDevice -Class Net -ErrorAction SilentlyContinue | Where-Object { $_.InstanceId -like 'SWD\WINTUN\*' } | ForEach-Object { [pscustomobject]@{InstanceId=$_.InstanceId;FriendlyName=$_.FriendlyName;Status=[string]$_.Status;Present=[bool]$_.Present} });
ConvertTo-Json -Compress -InputObject ([pscustomobject]@{live=$live;dev=$d})`

func psRun(ctx context.Context, script string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = wincon.HiddenAttr()
	return cmd.Output()
}

// removeDeadTun — Get-PnpDevice (значения Status не зависят от языка ОС) + pnputil /remove-device по каждому отобранному устройству.
func removeDeadTun(ctx context.Context, own []string) (Report, error) {
	rep := Report{Found: []string{}, Removed: []string{}, Unremoved: []string{}}
	out, err := psRun(ctx, listDeadTunPS)
	if err != nil {
		return rep, fmt.Errorf("перечень wintun-устройств: %w", err)
	}
	var v struct {
		Live []string    `json:"live"`
		Dev  []tunDevRaw `json:"dev"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		// один элемент PowerShell отдаёт не массивом — разбираем вторым видом
		var w struct {
			Live json.RawMessage `json:"live"`
			Dev  json.RawMessage `json:"dev"`
		}
		if json.Unmarshal(out, &w) != nil {
			return rep, fmt.Errorf("разбор перечня: %w", err)
		}
		v.Live, v.Dev = nil, nil
		_ = unmarshalOneOrMany(w.Live, &v.Live)
		_ = unmarshalOneOrMany(w.Dev, &v.Dev)
	}
	devs := make([]TunDevice, 0, len(v.Dev))
	for _, d := range v.Dev {
		devs = append(devs, TunDevice{InstanceID: d.InstanceId, FriendlyName: d.FriendlyName, Status: d.Status, Present: d.Present})
	}
	for _, d := range selectDeadTun(devs, v.Live) {
		label := d.InstanceID + " (" + d.FriendlyName + ", " + d.Status + ")"
		rep.Found = append(rep.Found, label)
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		cmd := exec.CommandContext(cctx, "pnputil.exe", "/remove-device", d.InstanceID)
		cmd.SysProcAttr = wincon.HiddenAttr()
		o, e := cmd.CombinedOutput()
		cancel()
		if e != nil {
			rep.Unremoved = append(rep.Unremoved, label+": "+strings.TrimSpace(string(o)))
			continue
		}
		rep.Removed = append(rep.Removed, label)
	}
	return rep, nil
}

type tunDevRaw struct {
	InstanceId   string `json:"InstanceId"`
	FriendlyName string `json:"FriendlyName"`
	Status       string `json:"Status"`
	Present      bool   `json:"Present"`
}

func unmarshalOneOrMany(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '[' {
		return json.Unmarshal(raw, dst)
	}
	return json.Unmarshal([]byte("["+string(raw)+"]"), dst)
}

// removeTunByName — GUID адаптера по имени (Get-NetAdapter, в том числе скрытые) и pnputil /remove-device SWD\WINTUN\{GUID}.
// Имя уже проверено на «наше» (ra3-<hex>-vpn|lan), в скрипт попадает только оно.
func removeTunByName(ctx context.Context, name string) error {
	out, err := psRun(ctx, "$a=Get-NetAdapter -Name '"+name+"' -IncludeHidden -ErrorAction SilentlyContinue; if($a){ $a.InterfaceGuid }")
	if err != nil {
		return fmt.Errorf("поиск адаптера %s: %w", name, err)
	}
	guid := strings.TrimSpace(string(out))
	if guid == "" {
		return nil // уже исчез
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "pnputil.exe", "/remove-device", `SWD\WINTUN\`+guid)
	cmd.SysProcAttr = wincon.HiddenAttr()
	if o, e := cmd.CombinedOutput(); e != nil {
		return fmt.Errorf("удаление адаптера %s: %w: %s", name, e, strings.TrimSpace(string(o)))
	}
	return nil
}
