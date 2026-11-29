//go:build !windows

package desktop

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

func goos() string { return runtime.GOOS }

// rssMB is this process's resident memory, in MB.
func rssMB() int {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return 0
	}
	kb, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return kb / 1024
}
