package runner

import (
	"os/exec"
	"syscall"
)

// HideWindow keeps powershell and ssh from flashing a console window when
// uniq runs as a tray app (GUI subsystem, no console of its own).
func HideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
