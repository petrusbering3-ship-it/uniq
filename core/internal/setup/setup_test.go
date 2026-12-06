package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"uniq/internal/config"
	"uniq/internal/memory"
)

type fakePlatform struct{ calls []string }

func (f *fakePlatform) AddShortcut(exe string) error {
	f.calls = append(f.calls, "shortcut "+exe)
	return nil
}
func (f *fakePlatform) RemoveShortcut() error { f.calls = append(f.calls, "-shortcut"); return nil }
func (f *fakePlatform) SetAutostart(exe string, on bool) error {
	if on {
		f.calls = append(f.calls, "autostart "+exe)
	} else {
		f.calls = append(f.calls, "-autostart")
	}
	return nil
}
func (f *fakePlatform) Autostart() bool { return false }
func (f *fakePlatform) AddUninstallEntry(exe, dir, v string) error {
	f.calls = append(f.calls, "uninstall-entry "+v)
	return nil
}
func (f *fakePlatform) RemoveUninstallEntry() error {
	f.calls = append(f.calls, "-uninstall-entry")
	return nil
}

func TestEnsureKeyMakesAWorkingKeyOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".ssh", KeyName)
	pub, created, err := EnsureKey(p)
	if err != nil || !created || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Fatalf("%v %v %q", err, created, pub)
	}
	priv, _ := os.ReadFile(p)
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		t.Fatalf("ssh cannot read the private key: %v", err)
	}
	if got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))); !strings.HasPrefix(pub, got) {
		t.Fatalf("public key does not match private key")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode %v", fi.Mode().Perm())
	}
	pub2, created2, err := EnsureKey(p)
	if err != nil || created2 || pub2 != pub {
		t.Fatalf("second run must keep the key: %v %v", err, created2)
	}
	// a private key without .pub is someone's: never overwrite it
	os.Remove(p + ".pub")
	if _, _, err := EnsureKey(p); err == nil {
		t.Fatal("must refuse to overwrite a lone private key")
	}
}

func TestEnsureConfigKeepsUserEdits(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "uniq.json")
	if err := EnsureConfig(p, dir, "/k"); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(p)
	if err != nil || c.SSHKey != "/k" || len(c.Nodes) != 3 {
		t.Fatalf("fresh config: %v %+v", err, c)
	}
	os.WriteFile(p, []byte(`{"head":"box","nodes":[{"name":"box","host":"10.0.0.5","rpcPorts":[50052]}],"big":{"name":"B","profile":"big","needs":["box"]},"small":{"name":"S","profile":"small","needs":["box"]},"custom":1}`), 0o644)
	if err := EnsureConfig(p, dir, "/k2"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["sshKey"] != "/k2" || m["custom"] != float64(1) || m["head"] != "box" {
		t.Fatalf("edits lost: %s", b)
	}
	// an existing key setting is left alone
	EnsureConfig(p, dir, "/other")
	c, _ = config.Load(p)
	if c.SSHKey != "/k2" {
		t.Fatalf("sshKey overwritten: %s", c.SSHKey)
	}
}

func TestInstallAndUninstall(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "Downloads", "uniq.exe")
	os.MkdirAll(filepath.Dir(src), 0o755)
	os.WriteFile(src, []byte("binary v2"), 0o755)
	var ran []string
	fp := &fakePlatform{}
	o := Options{
		Exe: src, Dir: filepath.Join(root, "Programs", "Uniq"), DataDir: filepath.Join(root, "AppData", "uniq"),
		SSHDir: filepath.Join(root, ".ssh"), Version: "9.9", Platform: fp, Claude: "claude",
		RunCmd: func(name string, args ...string) (string, error) {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return "", nil
		},
	}
	// an older copy is installed (and maybe running): it is moved aside, not overwritten
	os.MkdirAll(o.Dir, 0o755)
	os.WriteFile(filepath.Join(o.Dir, "uniq.exe"), []byte("binary v1"), 0o755)

	st, err := Install(o)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(st.Exe); string(b) != "binary v2" || st.Exe != filepath.Join(o.Dir, "uniq.exe") {
		t.Fatalf("copy: %s %s", st.Exe, b)
	}
	if !st.KeyCreated || !st.MCP.Registered || len(st.Notes) != 0 {
		t.Fatalf("state: %+v", st)
	}
	want := "claude mcp add --scope user uniq-memory -- " + st.Exe + " mcp"
	if len(ran) != 2 || !strings.HasPrefix(ran[0], "claude mcp remove") || ran[1] != want {
		t.Fatalf("claude calls: %q", ran)
	}
	if strings.Join(fp.calls, "|") != "shortcut "+st.Exe+"|autostart "+st.Exe+"|uninstall-entry 9.9" {
		t.Fatalf("platform: %q", fp.calls)
	}
	c, err := config.Load(filepath.Join(o.DataDir, "uniq.json"))
	if err != nil || c.SSHKey != st.KeyPath {
		t.Fatalf("config: %v %+v", err, c)
	}
	mem, _ := memory.NewFileStore(filepath.Join(o.DataDir, "memory.json"))
	for _, k := range []string{"ssh-key", "claude-mcp", "uniq-installed"} {
		if r, _ := mem.Check("mgmt", k); !r.Found {
			t.Fatalf("memory has no mgmt/%s", k)
		}
	}
	info := GetInfo(c, "")
	if !info.Installed || info.PublicKey == "" || !info.MCP.Registered || len(info.Nodes) != 3 {
		t.Fatalf("info: %+v", info)
	}

	// running the install again (an update) keeps the key
	st2, err := Install(o)
	if err != nil || st2.KeyCreated {
		t.Fatalf("reinstall: %v %+v", err, st2)
	}

	ran, fp.calls = nil, nil
	Uninstall(o)
	if len(ran) != 1 || !strings.HasPrefix(ran[0], "claude mcp remove --scope user uniq-memory") {
		t.Fatalf("uninstall claude: %q", ran)
	}
	if len(fp.calls) != 3 {
		t.Fatalf("uninstall platform: %q", fp.calls)
	}
	if _, err := os.Stat(st.KeyPath); err != nil {
		t.Fatal("uninstall must keep the ssh key (the nodes trust it)")
	}
	if GetInfo(c, "").Installed {
		t.Fatal("still installed after uninstall")
	}
}

func TestInstallWithoutClaude(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "uniq.exe")
	os.WriteFile(src, []byte("x"), 0o755)
	t.Setenv("PATH", root) // no claude here
	t.Setenv("HOME", root)
	st, err := Install(Options{Exe: src, Dir: filepath.Join(root, "Uniq"), DataDir: filepath.Join(root, "data"), SSHDir: filepath.Join(root, ".ssh")})
	if err != nil {
		t.Fatal(err)
	}
	if st.MCP.Registered || !strings.Contains(st.MCP.Command, "uniq-memory -- ") || st.MCP.Message == "" {
		t.Fatalf("mcp: %+v", st.MCP)
	}
}

func TestNodeCommands(t *testing.T) {
	cmds := NodeCommands(config.Default(), "ssh-ed25519 AAA x")
	got := map[string]string{}
	for _, c := range cmds {
		got[c.Name] = c.Command
	}
	if !strings.Contains(got["pc"], "--name pc --gpu --dual-boot --mgmt-key") || strings.Contains(got["pc"], "--head") {
		t.Fatalf("pc: %s", got["pc"])
	}
	if !strings.Contains(got["box"], `--head --peers "pc=192.168.1.10,laptop=192.168.1.12"`) {
		t.Fatalf("box: %s", got["box"])
	}
	if !strings.HasPrefix(got["laptop"], "wget -qO setup-node.sh "+ScriptURL+" && bash setup-node.sh --name laptop --mgmt-key") {
		t.Fatalf("laptop: %s", got["laptop"])
	}
}
