//go:build windows

package platform

import (
	"context"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WatchPower — события сна/пробуждения из PowerRegisterSuspendResumeNotification (callback без окна, без опроса).
// Канал с буфером; закрывается с ctx. Resume шлётся и по PBT_APMRESUMEAUTOMATIC, и по PBT_APMRESUMESUSPEND (если Suspend ещё
// не снят), чтобы не потерять пробуждение без пользователя.
var (
	powrprof       = windows.NewLazySystemDLL("powrprof.dll")
	pPowerRegister = powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	pPowerUnreg    = powrprof.NewProc("PowerUnregisterSuspendResumeNotification")
	powerOnce      sync.Once
	powerCb        uintptr
	powerMu        sync.Mutex
	powerSubs      = map[int]chan PowerEvent{}
	powerSeq       int
	powerSleeping  bool
)

const (
	pbtApmSuspend         = 0x4
	pbtApmResumeSuspend   = 0x7
	pbtApmResumeAutomatic = 0x12
	deviceNotifyCallback  = 2
)

func powerFan(e PowerEvent) {
	powerMu.Lock()
	for _, ch := range powerSubs {
		select {
		case ch <- e:
		default:
		}
	}
	powerMu.Unlock()
}

func WatchPower(ctx context.Context) <-chan PowerEvent {
	out := make(chan PowerEvent, 8)
	powerOnce.Do(func() {
		powerCb = syscall.NewCallback(func(_ uintptr, typ0 uintptr, _ uintptr) uintptr {
			typ := uint32(typ0)
			switch typ {
			case pbtApmSuspend:
				powerMu.Lock()
				powerSleeping = true
				powerMu.Unlock()
				powerFan(PowerSuspend)
			case pbtApmResumeAutomatic:
				powerMu.Lock()
				powerSleeping = false
				powerMu.Unlock()
				powerFan(PowerResume)
			case pbtApmResumeSuspend:
				powerMu.Lock()
				was := powerSleeping
				powerSleeping = false
				powerMu.Unlock()
				if was {
					powerFan(PowerResume)
				}
			}
			return 0
		})
	})
	var h uintptr
	params := struct{ cb, ctx uintptr }{cb: powerCb}
	if r, _, _ := pPowerRegister.Call(deviceNotifyCallback, uintptr(unsafe.Pointer(&params)), uintptr(unsafe.Pointer(&h))); r != 0 {
		h = 0
	}
	powerMu.Lock()
	powerSeq++
	id := powerSeq
	powerSubs[id] = out
	powerMu.Unlock()
	go func() {
		<-ctx.Done()
		if h != 0 {
			_, _, _ = pPowerUnreg.Call(h)
		}
		powerMu.Lock()
		delete(powerSubs, id)
		powerMu.Unlock()
		close(out)
	}()
	return out
}
