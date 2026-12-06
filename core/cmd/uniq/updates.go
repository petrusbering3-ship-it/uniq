package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"fyne.io/systray"

	"uniq/internal/cli"
	"uniq/internal/setup"
	"uniq/internal/update"
)

// prefs.json in the data folder: tray settings that are not cluster config.
type prefs struct {
	AutoUpdate *bool `json:"autoUpdate,omitempty"` // nil = on
}

func loadPrefs(dir string) prefs {
	var p prefs
	if b, err := os.ReadFile(filepath.Join(dir, "prefs.json")); err == nil {
		json.Unmarshal(b, &p)
	}
	return p
}

func savePrefs(dir string, p prefs) {
	b, _ := json.MarshalIndent(p, "", "  ")
	os.WriteFile(filepath.Join(dir, "prefs.json"), b, 0o644)
}

func (p prefs) autoUpdate() bool { return p.AutoUpdate == nil || *p.AutoUpdate }

// updateMenu adds "Check for updates" and "Update automatically", and starts
// the background check (shortly after start, then every 6 hours).
func (t *trayUI) updateMenu() {
	checkNow := systray.AddMenuItem("Check for updates", "Build "+cli.Build)
	auto := systray.AddMenuItemCheckbox("Update automatically", "Install new builds from GitHub when Uniq is idle", loadPrefs(t.dataDir).autoUpdate())
	on(checkNow, func() { t.checkUpdate(true) })
	on(auto, func() {
		want := !auto.Checked()
		savePrefs(t.dataDir, prefs{AutoUpdate: &want})
		check(auto, want)
	})
	go func() {
		// the copy an update replaced
		time.Sleep(15 * time.Second)
		os.Remove(exe() + ".old")
	}()
	go func() {
		time.Sleep(45 * time.Second)
		for {
			if loadPrefs(t.dataDir).autoUpdate() {
				t.checkUpdate(false)
			}
			time.Sleep(6 * time.Hour)
		}
	}()
}

// checkUpdate looks for a newer build and installs it. manual: the user asked,
// so say what happened; otherwise stay quiet unless an update is installed.
func (t *trayUI) checkUpdate(manual bool) {
	if offerInstall && !isInstalled() {
		if manual {
			messageBox("Install Uniq first (run it and press Yes). Only the installed copy updates itself.", "Uniq", mbInfo)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := update.New(exeName)
	rel, err := c.Latest(ctx)
	if err != nil {
		log.Printf("update check: %v", err)
		if manual {
			messageBox("Could not check for updates:\n\n"+err.Error(), "Uniq", mbError)
		}
		return
	}
	have := update.Build(cli.Build)
	if rel.Build <= have {
		if manual {
			messageBox(fmt.Sprintf("Uniq is up to date (build %d).", have), "Uniq", mbInfo)
		}
		return
	}
	if manual && messageBox(fmt.Sprintf("Build %d is out (you have %s). Install it now? Uniq restarts.", rel.Build, cli.Build), "Uniq", mbYesNoCancel|mbQuestion) != idYes {
		return
	}
	path, err := c.Download(ctx, rel, filepath.Dir(exe()))
	if err != nil {
		log.Printf("update download: %v", err)
		if manual {
			messageBox("Update failed:\n\n"+err.Error(), "Uniq", mbError)
		}
		return
	}
	defer os.Remove(path)
	// never in the middle of an answer
	for i := 0; t.core.Cluster.Active() && i < 120; i++ {
		time.Sleep(5 * time.Second)
	}
	if _, err := setup.CopySelf(path, exe()); err != nil {
		log.Printf("update install: %v", err)
		if manual {
			messageBox("Update failed:\n\n"+err.Error(), "Uniq", mbError)
		}
		return
	}
	log.Printf("updated to build %d, restarting", rel.Build)
	t.restart()
}
