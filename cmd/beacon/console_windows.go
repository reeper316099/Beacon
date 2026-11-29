//go:build windows

package main

import (
	"os"
	"syscall"
)

// attachConsole lets the GUI-subsystem Beacon.exe print CLI output to the terminal that started it.
func attachConsole() {
	const attachParentProcess = ^uintptr(0)
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("AttachConsole").Call(attachParentProcess)
	if r == 0 {
		return // not started from a terminal
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}
