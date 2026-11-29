//go:build !windows

package apps

import (
	"os/exec"
	"syscall"
)

func hideWindow(*exec.Cmd) {}

func detach(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
