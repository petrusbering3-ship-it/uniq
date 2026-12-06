// Package setup installs Uniq on the management laptop: it copies the binary,
// writes the config, makes the SSH key the nodes trust, registers the shared
// memory with Claude Code (MCP) and seeds memory. The OS-specific parts
// (shortcuts, autostart, the uninstall entry) sit behind Platform, so the rest
// is tested on any OS.
package setup

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"uniq/internal/config"
	"uniq/internal/memory"
	"uniq/internal/runner"
)

// MCPName is the name the shared memory is registered under in Claude Code.
const MCPName = "uniq-memory"

// ScriptURL is setup-node.sh in the (public) repo.
const ScriptURL = "https://raw.githubusercontent.com/petrusbering3-ship-it/uniq/main/nodes/setup-node.sh"

// KeyName is the SSH key file under ~/.ssh.
const KeyName = "uniq_ed25519"

// Platform does what only the OS can: Start Menu, autostart, Apps & features.
type Platform interface {
	AddShortcut(exe string) error
	RemoveShortcut() error
	SetAutostart(exe string, on bool) error
	Autostart() bool
	AddUninstallEntry(exe, dir, version string) error
	RemoveUninstallEntry() error
}

type Options struct {
	Exe      string // the running binary
	Dir      string // install folder, e.g. %LOCALAPPDATA%\Programs\Uniq
	DataDir  string // %APPDATA%\uniq
	SSHDir   string // %USERPROFILE%\.ssh
	ExeName  string // uniq.exe
	Version  string
	Platform Platform
	// Claude is the claude CLI ("" = look it up). RunCmd runs it (nil = exec).
	Claude string
	RunCmd func(name string, args ...string) (string, error)
}

type MCPState struct {
	Registered bool   `json:"registered"`
	Command    string `json:"command"` // what to run by hand if it is not registered
	Message    string `json:"message,omitempty"`
}

// State is written to setup.json and shown in the app.
type State struct {
	Version     string    `json:"version"`
	InstalledAt time.Time `json:"installedAt"`
	Exe         string    `json:"exe"`
	KeyPath     string    `json:"keyPath"`
	KeyCreated  bool      `json:"keyCreated"`
	MCP         MCPState  `json:"mcp"`
	Seeded      int       `json:"seeded"`
	Notes       []string  `json:"notes,omitempty"` // steps that did not work
}

// Install does the whole install and returns what happened. A failing optional
// step (MCP, shortcut, autostart) is recorded in Notes; it does not stop the rest.
func Install(o Options) (*State, error) {
	if o.ExeName == "" {
		o.ExeName = filepath.Base(o.Exe)
	}
	st := &State{Version: o.Version, InstalledAt: time.Now().UTC()}
	note := func(format string, a ...any) { st.Notes = append(st.Notes, fmt.Sprintf(format, a...)) }

	// 1. the binary
	exe, err := CopySelf(o.Exe, filepath.Join(o.Dir, o.ExeName))
	if err != nil {
		return nil, fmt.Errorf("copy to %s: %w", o.Dir, err)
	}
	st.Exe = exe

	// 2. SSH key the nodes trust
	keyPath := filepath.Join(o.SSHDir, KeyName)
	if _, created, err := EnsureKey(keyPath); err != nil {
		return nil, fmt.Errorf("ssh key: %w", err)
	} else {
		st.KeyPath, st.KeyCreated = keyPath, created
	}

	// 3. config that uses the key
	if err := EnsureConfig(filepath.Join(o.DataDir, "uniq.json"), o.DataDir, keyPath); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	// 4. memory: seed, and record the install so other agents know
	if mem, err := memory.NewFileStore(filepath.Join(o.DataDir, "memory.json")); err != nil {
		note("memory: %v", err)
	} else {
		st.Seeded, _ = memory.ApplySeed(mem, "uniq")
		mem.Save(memory.SaveRequest{Kind: memory.Change, Subject: "mgmt", Key: "uniq-installed", Value: "Uniq " + o.Version + " installed at " + exe + ", starts with Windows, tray icon", Project: "uniq"})
		mem.Save(memory.SaveRequest{Kind: memory.Change, Subject: "mgmt", Key: "ssh-key", Value: "ed25519 key " + keyPath + " (uniq-core uses it to run commands on the nodes as user uniq)", Why: "nodes only accept key logins", Project: "uniq"})
	}

	// 5. Claude Code gets the shared memory
	st.MCP = RegisterMCP(o, exe)
	if st.MCP.Registered {
		if mem, err := memory.NewFileStore(filepath.Join(o.DataDir, "memory.json")); err == nil {
			mem.Save(memory.SaveRequest{Kind: memory.Change, Subject: "mgmt", Key: "claude-mcp", Value: "Claude Code has the shared memory as MCP server " + MCPName + " (user scope): " + exe + " mcp", Project: "uniq"})
		}
	}

	// 6. Start Menu, autostart, Apps & features
	if p := o.Platform; p != nil {
		if err := p.AddShortcut(exe); err != nil {
			note("Start Menu shortcut: %v", err)
		}
		if err := p.SetAutostart(exe, true); err != nil {
			note("autostart: %v", err)
		}
		if err := p.AddUninstallEntry(exe, o.Dir, o.Version); err != nil {
			note("uninstall entry: %v", err)
		}
	}

	return st, WriteState(o.DataDir, st)
}

// Uninstall undoes Install except for the data folder (memory, chats, config)
// and the SSH key, which the nodes still trust. The caller removes the
// install folder once this process has exited.
func Uninstall(o Options) []string {
	var notes []string
	if p := o.Platform; p != nil {
		for what, err := range map[string]error{"shortcut": p.RemoveShortcut(), "autostart": p.SetAutostart("", false), "uninstall entry": p.RemoveUninstallEntry()} {
			if err != nil {
				notes = append(notes, what+": "+err.Error())
			}
		}
	}
	if claude := findClaude(o.Claude); claude != "" {
		run(o, claude, "mcp", "remove", "--scope", "user", MCPName)
	}
	if st, err := ReadState(o.DataDir); err == nil {
		st.MCP.Registered = false
		st.Exe = ""
		WriteState(o.DataDir, st)
	}
	return notes
}

// CopySelf copies the running binary to dst. A running copy already at dst
// (Uniq is open) cannot be overwritten on Windows but can be renamed, so it is
// moved aside first.
func CopySelf(src, dst string) (string, error) {
	a, _ := filepath.Abs(src)
	b, _ := filepath.Abs(dst)
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return b, nil
	}
	if err := os.MkdirAll(filepath.Dir(b), 0o755); err != nil {
		return "", err
	}
	if _, err := os.Stat(b); err == nil {
		old := b + ".old"
		os.Remove(old)
		if err := os.Rename(b, old); err != nil {
			return "", err
		}
	}
	in, err := os.Open(a)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tmp := b + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return b, os.Rename(tmp, b)
}

// EnsureKey makes an ed25519 key pair at path (and path.pub) unless one is
// there. Returns the public key line.
func EnsureKey(path string) (pub string, created bool, err error) {
	if b, err := os.ReadFile(path + ".pub"); err == nil {
		if _, err := os.Stat(path); err == nil {
			return strings.TrimSpace(string(b)), false, nil
		}
	}
	if _, err := os.Stat(path); err == nil {
		return "", false, fmt.Errorf("%s exists without %s.pub; not touching it", path, path)
	}
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", false, err
	}
	host, _ := os.Hostname()
	comment := "uniq@" + strings.ToLower(host)
	block, err := ssh.MarshalPrivateKey(sk, comment)
	if err != nil {
		return "", false, err
	}
	spk, err := ssh.NewPublicKey(pk)
	if err != nil {
		return "", false, err
	}
	pub = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(spk))) + " " + comment
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", false, err
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return "", false, err
	}
	if err := os.WriteFile(path+".pub", []byte(pub+"\n"), 0o644); err != nil {
		return "", false, err
	}
	return pub, true, nil
}

// EnsureConfig writes the example config at path, or adds sshKey to an
// existing one without touching anything else in it.
func EnsureConfig(path, dataDir, keyPath string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c := config.Default()
		c.SSHKey = keyPath
		if dataDir != config.DefaultDataDir() {
			c.DataDir = dataDir
		}
		out, _ := json.MarshalIndent(c, "", "  ")
		return os.WriteFile(path, out, 0o644)
	}
	if err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	if v, ok := m["sshKey"]; ok && string(v) != `""` {
		return nil
	}
	m["sshKey"], _ = json.Marshal(keyPath)
	out, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(path, out, 0o644)
}

// MCPCommand is the command that registers the shared memory with Claude Code.
func MCPCommand(exe string) []string {
	return []string{"claude", "mcp", "add", "--scope", "user", MCPName, "--", exe, "mcp"}
}

// RegisterMCP registers exe as Claude Code's uniq-memory server, replacing an
// older registration (an earlier install path).
func RegisterMCP(o Options, exe string) MCPState {
	cmd := MCPCommand(exe)
	st := MCPState{Command: quoteCmd(cmd)}
	claude := findClaude(o.Claude)
	if claude == "" {
		st.Message = "Claude Code (claude) was not found. Install it, then run the command, or reinstall Uniq."
		return st
	}
	run(o, claude, "mcp", "remove", "--scope", "user", MCPName) // fine if it was not there
	if out, err := run(o, claude, cmd[1:]...); err != nil {
		st.Message = strings.TrimSpace(err.Error() + " " + out)
		return st
	}
	st.Registered = true
	return st
}

func findClaude(given string) string {
	if given != "" {
		return given
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	// the native installer puts it in ~/.local/bin, which a fresh login may not have on PATH yet
	if h, err := os.UserHomeDir(); err == nil {
		name := "claude"
		if runtime.GOOS == "windows" {
			name = "claude.exe"
		}
		p := filepath.Join(h, ".local", "bin", name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func run(o Options, name string, args ...string) (string, error) {
	if o.RunCmd != nil {
		return o.RunCmd(name, args...)
	}
	c := exec.Command(name, args...)
	runner.HideWindow(c)
	out, err := c.CombinedOutput()
	return string(out), err
}

func quoteCmd(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		if strings.ContainsAny(s, " \t\"") {
			s = `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
		}
		q[i] = s
	}
	return strings.Join(q, " ")
}

// ---------------------------------------------------------------- state

func WriteState(dataDir string, st *State) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(filepath.Join(dataDir, "setup.json"), b, 0o644)
}

func ReadState(dataDir string) (*State, error) {
	b, err := os.ReadFile(filepath.Join(dataDir, "setup.json"))
	if err != nil {
		return nil, err
	}
	var st State
	return &st, json.Unmarshal(b, &st)
}

// ---------------------------------------------------------------- what the app shows

type NodeCommand struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

type Info struct {
	Installed bool          `json:"installed"`
	State     *State        `json:"state,omitempty"`
	KeyPath   string        `json:"keyPath"`
	PublicKey string        `json:"publicKey"`
	MCP       MCPState      `json:"mcp"`
	Nodes     []NodeCommand `json:"nodes"`
}

// GetInfo is what Settings → Setup shows: the public key and the exact
// command for each node.
func GetInfo(cfg *config.Config, exe string) Info {
	in := Info{KeyPath: cfg.SSHKey}
	if st, err := ReadState(cfg.DataDir); err == nil {
		in.State = st
		in.Installed = st.Exe != ""
		in.MCP = st.MCP
		if in.KeyPath == "" {
			in.KeyPath = st.KeyPath
		}
		if st.Exe != "" {
			exe = st.Exe
		}
	}
	if in.MCP.Command == "" && exe != "" {
		in.MCP.Command = quoteCmd(MCPCommand(exe))
	}
	if in.KeyPath != "" {
		if b, err := os.ReadFile(in.KeyPath + ".pub"); err == nil {
			in.PublicKey = strings.TrimSpace(string(b))
		}
	}
	in.Nodes = NodeCommands(cfg, in.PublicKey)
	return in
}

// NodeCommands builds the one command to run on each node, as root on a fresh
// Debian minimal (which has wget but often neither curl nor sudo).
func NodeCommands(cfg *config.Config, pub string) []NodeCommand {
	if pub == "" {
		pub = "<public key>"
	}
	var out []NodeCommand
	for _, n := range cfg.Nodes {
		a := []string{"--name", n.Name}
		if n.DualBoot {
			a = append(a, "--gpu", "--dual-boot")
		}
		if n.Name == cfg.Head {
			var peers []string
			for _, p := range cfg.Nodes {
				if p.Name != n.Name {
					peers = append(peers, p.Name+"="+p.Host)
				}
			}
			a = append(a, "--head")
			if len(peers) > 0 {
				a = append(a, "--peers", `"`+strings.Join(peers, ",")+`"`)
			}
		}
		a = append(a, "--mgmt-key", `"`+pub+`"`)
		out = append(out, NodeCommand{Name: n.Name, Command: "wget -qO setup-node.sh " + ScriptURL + " && bash setup-node.sh " + strings.Join(a, " ")})
	}
	return out
}
