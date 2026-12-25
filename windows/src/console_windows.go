//go:build windows

package main

import "syscall"

var (
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleCP  = kernel32.NewProc("SetConsoleCP")
	procSetConsoleOut = kernel32.NewProc("SetConsoleOutputCP")
)

func init() {
	// UTF-8 в консоли Windows, чтобы корректно отображалась кириллица.
	procSetConsoleCP.Call(65001)
	procSetConsoleOut.Call(65001)
}
