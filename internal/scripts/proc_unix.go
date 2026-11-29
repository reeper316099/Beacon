//go:build !windows

package scripts

import (
	"os"
	"os/exec"
	"syscall"
)

// newGroup makes the child lead its own process group, so the whole tree can be stopped.
func newGroup(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(c *exec.Cmd, hard bool) {
	if c.Process == nil {
		return
	}
	sig := syscall.SIGTERM
	if hard {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(-c.Process.Pid, sig); err != nil {
		_ = c.Process.Signal(os.Signal(sig))
	}
}

func signalName(st *os.ProcessState) string {
	if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		switch ws.Signal() {
		case syscall.SIGTERM:
			return "SIGTERM"
		case syscall.SIGKILL:
			return "SIGKILL"
		case syscall.SIGINT:
			return "SIGINT"
		}
		return ws.Signal().String()
	}
	return ""
}
