//go:build !windows

package extensions

import (
	"os/exec"
	"syscall"
)

func isolate(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
