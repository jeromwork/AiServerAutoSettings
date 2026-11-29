//go:build !windows

package singbox

func platformExcludedPorts() []portRange { return nil }
