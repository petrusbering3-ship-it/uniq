// Uniq: the desktop app. One binary with a tray icon. It runs uniq-core
// in-process and opens the app in its own window (http://127.0.0.1:7777/).
//
//	uniq                 tray app (offers to install itself the first time)
//	uniq --background    tray app without opening the window (autostart)
//	uniq --portable      tray app without the install question
//	uniq install         install for this user
//	uniq uninstall       undo the install (memory and chats are kept)
//	uniq mcp | mem ...   every uniq-core command works too
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/systray"

	"uniq/internal/cli"
	"uniq/internal/config"
	"uniq/internal/setup"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] != "--background" && args[0] != "--portable" {
		attachConsole() // so `uniq.exe mem context` prints in the terminal it was run from
		var err error
		switch args[0] {
		case "install":
			err = install(false)
		case "uninstall":
			err = uninstall()
		default:
			err = cli.Main(args)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "uniq:", err)
			os.Exit(1)
		}
		return
	}
	runTray(has(args, "--background"), has(args, "--portable"))
}

func has(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

func exe() string {
	p, _ := os.Executable()
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func dataDir() string {
	d := config.DefaultDataDir()
	os.MkdirAll(d, 0o755)
	return d
}

func installOptions() setup.Options {
	home, _ := os.UserHomeDir()
	return setup.Options{
		Exe:      exe(),
		Dir:      installDir(),
		ExeName:  exeName,
		DataDir:  dataDir(),
		SSHDir:   filepath.Join(home, ".ssh"),
		Version:  cli.Version,
		Platform: platform{},
	}
}

// install copies Uniq into place and sets everything up. fromTray: started by
// double-click, so answer with message boxes and start the installed copy.
func install(fromTray bool) error {
	stopOtherCopies()
	st, err := setup.Install(installOptions())
	if err != nil {
		if fromTray {
			messageBox("Uniq could not be installed:\n\n"+err.Error(), "Uniq", mbError)
		}
		return err
	}
	msg := installSummary(st)
	if fromTray {
		messageBox(msg, "Uniq is installed", mbInfo)
		return startDetached(st.Exe, "--setup")
	}
	fmt.Println(msg)
	return nil
}

func installSummary(st *setup.State) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Uniq %s is installed in %s\n\n", st.Version, filepath.Dir(st.Exe))
	b.WriteString("• Start Menu, and it starts with Windows (tray icon)\n")
	if st.KeyCreated {
		fmt.Fprintf(&b, "• New SSH key for the nodes: %s\n", st.KeyPath)
	} else {
		fmt.Fprintf(&b, "• SSH key for the nodes: %s (already there, kept)\n", st.KeyPath)
	}
	if st.MCP.Registered {
		b.WriteString("• Claude Code has the shared memory (uniq-memory)\n")
	} else {
		fmt.Fprintf(&b, "• Claude Code memory NOT registered: %s\n  Run: %s\n", st.MCP.Message, st.MCP.Command)
	}
	for _, n := range st.Notes {
		fmt.Fprintf(&b, "• Skipped: %s\n", n)
	}
	b.WriteString("\nSettings → Setup in the app shows the one command to run on each node.")
	return b.String()
}

func uninstall() error {
	o := installOptions()
	stopOtherCopies()
	notes := setup.Uninstall(o)
	msg := "Uniq is uninstalled. Your memory, chats and settings stay in " + o.DataDir + ", and the SSH key stays in " + o.SSHDir + "."
	if len(notes) > 0 {
		msg += "\n\nNot everything could be removed:\n" + strings.Join(notes, "\n")
	}
	removeInstallDirLater(o.Dir)
	if !hasConsole() {
		messageBox(msg, "Uniq", mbInfo)
	} else {
		fmt.Println(msg)
	}
	return nil
}

// ---------------------------------------------------------------- tray

func runTray(background, portable bool) {
	dd := dataDir()
	logTo(filepath.Join(dd, "uniq.log"))

	if offerInstall && !portable && !isInstalled() {
		switch messageBox(installQuestion, "Uniq", mbYesNoCancel|mbQuestion) {
		case idYes:
			if err := install(true); err != nil {
				log.Printf("install: %v", err)
			}
			return
		case idCancel:
			return
		}
	}

	cfgPath := filepath.Join(dd, "uniq.json")
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		home, _ := os.UserHomeDir()
		key := filepath.Join(home, ".ssh", setup.KeyName)
		if _, err := os.Stat(key); err != nil {
			key = ""
		}
		setup.EnsureConfig(cfgPath, dd, key)
	}
	core, err := cli.Start(cfgPath)
	if err != nil {
		messageBox("Uniq could not start:\n\n"+err.Error()+"\n\nFix the settings file:\n"+cfgPath, "Uniq", mbError)
		openPath(dd)
		return
	}
	page := core.URL() + "/"
	if hasSetup(os.Args) {
		page += "#/settings"
	}
	if runningAt(core.URL()) {
		// already in the tray: just show the window
		if !background {
			openWindow(page)
		}
		return
	}
	ln, err := net.Listen("tcp", core.Cfg.Listen)
	if err != nil {
		messageBox("Something else is using "+core.Cfg.Listen+":\n\n"+err.Error()+"\n\nChange \"listen\" in "+cfgPath, "Uniq", mbError)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		if err := core.Serve(ctx, ln); err != nil {
			log.Printf("serve: %v", err)
		}
		close(served)
	}()
	t := &trayUI{core: core, page: page, cfgPath: cfgPath, dataDir: dd}
	t.stop = func() {
		cancel()
		select {
		case <-served:
		case <-time.After(4 * time.Second):
		}
	}
	core.OnCluster = t.cluster
	if !background {
		openWindow(page)
	}
	systray.Run(t.ready, t.stop)
}

func hasSetup(args []string) bool { return has(args, "--setup") }

// runningAt reports whether a uniq-core already answers at base.
func runningAt(base string) bool {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	r, err := c.Get(base + "/api/health")
	if err != nil {
		return false
	}
	defer r.Body.Close()
	var h struct{ Name string }
	json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&h)
	return h.Name == "uniq-core"
}

// logTo sends the log to path, keeping one older file.
func logTo(path string) {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 2<<20 {
		os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags)
}

const installQuestion = `Install Uniq on this laptop?

• Uniq goes in your Start Menu and starts with Windows (tray icon)
• It makes the SSH key your cluster nodes will trust
• Claude Code gets the shared memory, in every project

Yes: install.   No: just run it this time.`
