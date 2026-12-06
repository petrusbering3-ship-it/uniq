//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Uniq the tray app is made for the Windows management laptop. Elsewhere it
// runs (handy for development) but does not install itself.
const (
	exeName           = "uniq"
	offerInstall      = false
	supportsAutostart = false

	mbInfo        = 0
	mbError       = 1
	mbQuestion    = 0
	mbYesNoCancel = 0
	idYes         = 6
	idCancel      = 2
)

func installDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "uniq", "bin")
}

func isInstalled() bool { return true }

func messageBox(text, title string, flags uint32) int {
	fmt.Fprintf(os.Stderr, "%s: %s\n", title, text)
	return 7 // "no"
}

func attachConsole()        {}
func hasConsole() bool      { return true }
func stopOtherCopies()      {}
func openWindow(url string) { openPath(url) }
func openPath(p string)     { exec.Command("xdg-open", p).Start() }

func startDetached(path string, args ...string) error { return exec.Command(path, args...).Start() }

func removeInstallDirLater(dir string) {}

type platform struct{}

var errNotWindows = errors.New("only on Windows")

func (platform) AddShortcut(string) error { return errNotWindows }
func (platform) RemoveShortcut() error    { return nil }
func (platform) SetAutostart(_ string, on bool) error {
	if on {
		return errNotWindows
	}
	return nil
}
func (platform) Autostart() bool                                { return false }
func (platform) AddUninstallEntry(string, string, string) error { return errNotWindows }
func (platform) RemoveUninstallEntry() error                    { return nil }
