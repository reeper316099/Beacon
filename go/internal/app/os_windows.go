//go:build windows

package app

import (
	"os"
	"os/exec"
	"syscall"
)

func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

// MoveToTrash sends a file or folder to the Recycle Bin (never a permanent delete). The path reaches
// PowerShell through an environment variable, so it is never parsed as script text.
func MoveToTrash(path string) error {
	const script = `$p = $env:BEACON_TRASH_PATH; Add-Type -AssemblyName Microsoft.VisualBasic; ` +
		`if (Test-Path -LiteralPath $p -PathType Container) { [Microsoft.VisualBasic.FileIO.FileSystem]::DeleteDirectory($p, 'OnlyErrorDialogs', 'SendToRecycleBin') } ` +
		`else { [Microsoft.VisualBasic.FileIO.FileSystem]::DeleteFile($p, 'OnlyErrorDialogs', 'SendToRecycleBin') }`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "BEACON_TRASH_PATH="+path)
	hideWindow(cmd)
	return cmd.Run()
}
