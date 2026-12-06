package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"uniq/internal/runner"
)

const (
	exeName           = "uniq.exe"
	offerInstall      = true
	supportsAutostart = true

	mbInfo        = windows.MB_OK | windows.MB_ICONINFORMATION
	mbError       = windows.MB_OK | windows.MB_ICONERROR
	mbQuestion    = windows.MB_ICONQUESTION
	mbYesNoCancel = windows.MB_YESNOCANCEL
	idYes         = 6 // IDYES
	idCancel      = 2 // IDCANCEL

	runKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\Uniq`
)

func installDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		h, _ := os.UserHomeDir()
		base = filepath.Join(h, "AppData", "Local")
	}
	return filepath.Join(base, "Programs", "Uniq")
}

func isInstalled() bool {
	return strings.EqualFold(filepath.Clean(filepath.Dir(exe())), filepath.Clean(installDir()))
}

func messageBox(text, title string, flags uint32) int {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(title)
	r, _ := windows.MessageBox(0, t, c, flags|windows.MB_SETFOREGROUND)
	return int(r)
}

var (
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsol = kernel32.NewProc("AttachConsole")
	attached         bool
)

// attachConsole: Uniq is a GUI program, so it has no console. When run from a
// terminal, borrow the terminal's so output shows. Pipes (Claude Code running
// `uniq.exe mcp`) are left alone.
func attachConsole() {
	if h, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil && h != 0 && h != windows.InvalidHandle {
		attached = true
		return
	}
	const attachParent = ^uintptr(0) // ATTACH_PARENT_PROCESS
	if r, _, _ := procAttachConsol.Call(attachParent); r == 0 {
		return
	}
	attached = true
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	if f, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
		os.Stdin = f
	}
	fmt.Println()
}

func hasConsole() bool { return attached }

func edgePath() string {
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if b := os.Getenv(env); b != "" {
			p := filepath.Join(b, "Microsoft", "Edge", "Application", "msedge.exe")
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

// openWindow shows the app in its own window (Edge app mode: no tabs, no
// address bar), or in the default browser if Edge is missing.
func openWindow(url string) {
	if e := edgePath(); e != "" {
		if exec.Command(e, "--app="+url, "--window-size=1280,820").Start() == nil {
			return
		}
	}
	openPath(url)
}

func openPath(p string) {
	c := exec.Command("rundll32", "url.dll,FileProtocolHandler", p)
	c.Start()
}

func startDetached(path string, args ...string) error {
	c := exec.Command(path, args...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	return c.Start()
}

// stopOtherCopies ends other running uniq.exe tray processes, so the install
// can replace the binary and the new one gets the port.
func stopOtherCopies() {
	c := exec.Command("taskkill", "/F", "/IM", exeName, "/FI", "PID ne "+strconv.Itoa(os.Getpid()))
	runner.HideWindow(c)
	c.Run()
}

// removeInstallDirLater deletes the install folder after this process exits
// (a running exe cannot delete itself).
func removeInstallDirLater(dir string) {
	if !strings.EqualFold(filepath.Base(dir), "Uniq") {
		return // only ever our own folder
	}
	c := exec.Command("cmd.exe")
	c.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000 | windows.DETACHED_PROCESS,
		CmdLine:       `cmd.exe /c ping -n 3 127.0.0.1 >nul & rmdir /s /q "` + dir + `"`,
	}
	c.Start()
}

// ---------------------------------------------------------------- setup.Platform

type platform struct{}

func shortcutPath() string {
	return filepath.Join(os.Getenv("APPDATA"), "Microsoft", "Windows", "Start Menu", "Programs", "Uniq.lnk")
}

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (platform) AddShortcut(exe string) error {
	script := "$s=(New-Object -ComObject WScript.Shell).CreateShortcut(" + psQuote(shortcutPath()) + ");" +
		"$s.TargetPath=" + psQuote(exe) + ";$s.WorkingDirectory=" + psQuote(filepath.Dir(exe)) + ";" +
		"$s.IconLocation=" + psQuote(exe+",0") + ";$s.Description='Uniq';$s.Save()"
	c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	runner.HideWindow(c)
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (platform) RemoveShortcut() error {
	if err := os.Remove(shortcutPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (platform) SetAutostart(exe string, on bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue("Uniq"); err != nil && err != registry.ErrNotExist {
			return err
		}
		return nil
	}
	return k.SetStringValue("Uniq", `"`+exe+`" --background`)
}

func (platform) Autostart() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue("Uniq")
	return err == nil
}

// AddUninstallEntry lists Uniq in Settings → Apps.
func (platform) AddUninstallEntry(exe, dir, version string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	size := uint32(0)
	if fi, err := os.Stat(exe); err == nil {
		size = uint32(fi.Size() / 1024)
	}
	for name, v := range map[string]string{
		"DisplayName":     "Uniq",
		"DisplayVersion":  version,
		"Publisher":       "Uniq",
		"DisplayIcon":     exe + ",0",
		"InstallLocation": dir,
		"UninstallString": `"` + exe + `" uninstall`,
	} {
		if err := k.SetStringValue(name, v); err != nil {
			return err
		}
	}
	k.SetDWordValue("NoModify", 1)
	k.SetDWordValue("NoRepair", 1)
	k.SetDWordValue("EstimatedSize", size)
	return nil
}

func (platform) RemoveUninstallEntry() error {
	if err := registry.DeleteKey(registry.CURRENT_USER, uninstallKey); err != nil && err != registry.ErrNotExist {
		return err
	}
	return nil
}
