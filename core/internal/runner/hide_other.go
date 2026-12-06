//go:build !windows

package runner

import "os/exec"

// HideWindow does nothing outside Windows.
func HideWindow(*exec.Cmd) {}
