//go:build darwin && !cgo

package main

import "context"

// startTray — macOS без cgo (кросс-сборка): значка в строке меню нет, остальное работает.
func startTray(context.Context, string, func()) func() { return func() {} }

// trayURL — адрес страницы для значка (здесь не нужен).
func trayURL(string) {}
