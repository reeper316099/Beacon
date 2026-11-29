//go:build !windows

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

func hideWindow(*exec.Cmd) {}

// MoveToTrash moves a file or folder to the user's trash (never a permanent delete).
func MoveToTrash(path string) error {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "linux" {
		if exec.Command("gio", "trash", "--", path).Run() == nil {
			return nil
		}
		dir := filepath.Join(home, ".local", "share", "Trash", "files")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		return os.Rename(path, filepath.Join(dir, fmt.Sprintf("%s.%d", filepath.Base(path), time.Now().Unix())))
	}
	return os.Rename(path, filepath.Join(home, ".Trash", fmt.Sprintf("%s %d", filepath.Base(path), time.Now().Unix())))
}
