//go:build !windows

package cleanup

import "context"

// removeDeadTun — no-op: на linux/darwin TUN-интерфейсы исчезают вместе с процессом, PnP-устройств нет.
func removeDeadTun(ctx context.Context, own []string) (Report, error) {
	return Report{Found: []string{}, Removed: []string{}, Unremoved: []string{errDeadTunUnsupported.Error()}}, nil
}

// removeTunByName — no-op: на linux/darwin адаптер исчезает вместе с процессом.
func removeTunByName(ctx context.Context, name string) error { return nil }
