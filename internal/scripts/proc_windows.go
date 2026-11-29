//go:build windows

package scripts

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func newGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 | 0x00000200} // no window, new process group
}

// killTree uses taskkill /T, which stops the whole tree (argv, no shell). Windows has no polite stop
// for console programs we don't own, so both stages force.
func killTree(c *exec.Cmd, _ bool) {
	if c.Process == nil {
		return
	}
	k := exec.Command("taskkill", "/pid", strconv.Itoa(c.Process.Pid), "/T", "/F")
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if k.Run() != nil {
		_ = c.Process.Kill()
	}
}

func signalName(*os.ProcessState) string { return "" }
