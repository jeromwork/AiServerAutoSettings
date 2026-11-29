//go:build windows

package install

// Windows: права проверяет сам Планировщик (schtasks вернёт отказ, он попадёт в журнал).
func canRegister() bool { return true }
