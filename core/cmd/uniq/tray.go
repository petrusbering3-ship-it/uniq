package main

import (
	"context"
	_ "embed"
	"log"
	"os"
	"runtime"
	"sync"

	"fyne.io/systray"

	"uniq/internal/cli"
	"uniq/internal/cluster"
)

//go:embed assets/icon.ico
var iconICO []byte

//go:embed assets/tray.png
var iconPNG []byte

type trayUI struct {
	core    *cli.Core
	page    string
	cfgPath string
	dataDir string
	stop    func()

	mu     sync.Mutex
	ready_ bool
	status *systray.MenuItem
	auto   *systray.MenuItem
	models map[string]*systray.MenuItem // by profile
}

func (t *trayUI) ready() {
	if runtime.GOOS == "windows" {
		systray.SetIcon(iconICO)
	} else {
		systray.SetIcon(iconPNG)
	}
	systray.SetTooltip("Uniq")
	systray.SetOnTapped(func() { openWindow(t.page) }) // left click opens, right click shows the menu

	cfg := t.core.Cfg
	open := systray.AddMenuItem("Open Uniq", "Open the app window")
	status := systray.AddMenuItem("Checking the cluster…", "")
	status.Disable()
	systray.AddSeparator()

	model := systray.AddMenuItem("Model", "Which model runs")
	auto := model.AddSubMenuItemCheckbox("Automatic", "Big model when the pc is free, small when it is gaming", true)
	on(auto, func() { t.setModel("") })
	models := map[string]*systray.MenuItem{}
	for _, m := range cfg.Models() {
		profile, tip := m.Profile, "Always this model"
		switch profile {
		case cfg.Big.Profile:
			tip = "Automatic uses this when the pc is free"
		case cfg.Small.Profile:
			tip = "Automatic uses this when the pc is gaming"
		}
		item := model.AddSubMenuItemCheckbox(m.Name, tip, false)
		models[profile] = item
		on(item, func() { t.setModel(profile) })
	}

	for _, n := range cfg.Nodes {
		if n.MAC == "" {
			continue // Wake-on-LAN is optional: no MAC, no menu item
		}
		name := n.Name
		on(systray.AddMenuItem("Wake "+name, "Send a Wake-on-LAN packet"), func() {
			if err := t.core.Cluster.Wake(name); err != nil {
				log.Printf("wake %s: %v", name, err)
			}
		})
	}
	systray.AddSeparator()

	if supportsAutostart {
		start := systray.AddMenuItemCheckbox("Start with Windows", "", platform{}.Autostart())
		on(start, func() {
			want := !start.Checked()
			if err := (platform{}).SetAutostart(exe(), want); err != nil {
				log.Printf("autostart: %v", err)
				return
			}
			if want {
				start.Check()
			} else {
				start.Uncheck()
			}
		})
	}
	on(systray.AddMenuItem("Edit settings (uniq.json)", "Nodes, IPs, MAC addresses, ssh users"), func() { openPath(t.cfgPath) })
	on(systray.AddMenuItem("Open data folder", "Memory, chats, tasks, log"), func() { openPath(t.dataDir) })
	on(systray.AddMenuItem("Restart", "Reload uniq.json"), t.restart)
	systray.AddSeparator()
	t.updateMenu()
	systray.AddSeparator()
	on(systray.AddMenuItem("Quit Uniq", ""), systray.Quit)
	on(open, func() { openWindow(t.page) })

	t.mu.Lock()
	t.status, t.auto, t.models = status, auto, models
	t.ready_ = true
	t.mu.Unlock()
	t.cluster(t.core.Cluster.Status())
}

// on runs fn for every click on item.
func on(item *systray.MenuItem, fn func()) {
	go func() {
		for range item.ClickedCh {
			fn()
		}
	}()
}

func (t *trayUI) setModel(profile string) {
	c := t.core.Cluster
	if err := c.SetManual(profile); err != nil {
		log.Printf("model: %v", err)
		return
	}
	if profile == "" {
		c.SetAuto(true)
	}
	t.cluster(c.Status())
	go c.Tick(context.Background())
}

// cluster updates the menu from a cluster status. Called by the controller.
func (t *trayUI) cluster(s cluster.Status) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready_ {
		return
	}
	text := StatusLine(s)
	t.status.SetTitle(text)
	systray.SetTooltip("Uniq · " + text)
	check(t.auto, s.Manual == "")
	for profile, item := range t.models {
		check(item, s.Manual == profile)
	}
}

// StatusLine is the one line the tray shows about the cluster.
func StatusLine(s cluster.Status) string {
	var text string
	switch {
	case s.Switching:
		text = "Switching model…"
	case s.Checked.IsZero():
		text = "Checking the cluster…"
	case !s.LlamaOK:
		text = "Model server not answering"
	case s.Model != "":
		text = "Model: " + s.Model
	default:
		text = "No model loaded"
	}
	if s.PCInWin {
		text += " · pc in Windows"
	}
	return text
}

func check(m *systray.MenuItem, on bool) {
	if on {
		m.Check()
	} else {
		m.Uncheck()
	}
}

// restart reloads uniq.json: stop serving, start a fresh copy, leave.
func (t *trayUI) restart() {
	t.stop()
	if err := startDetached(exe(), "--background"); err != nil {
		// the server is already stopped: say so and leave, not a tray icon that does nothing
		log.Printf("restart: %v", err)
		messageBox("Uniq stopped but could not start again:\n\n"+err.Error()+"\n\nStart it from the Start Menu.", "Uniq", mbError)
	}
	t.stop = func() {}
	systray.Quit()
	os.Exit(0)
}
