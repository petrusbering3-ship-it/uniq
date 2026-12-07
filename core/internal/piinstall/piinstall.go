// Package piinstall runs uniq-core itself on the always-on Pi: a system user, a
// config with an access token, a systemd service, and Tailscale Serve in front,
// so the app opens from any device on the tailnet (a Chromebook, a phone) even
// when the management laptop is off. The laptop can still manage it: it talks to
// the same address with the same token.
package piinstall

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"uniq/internal/config"
	"uniq/internal/relay"
	"uniq/internal/setup"
)

const (
	DefaultHTTPS = 8443
	Listen       = "127.0.0.1:7777"
	UserName     = "uniq"
	Home         = "/var/lib/uniq-core"
	BinPath      = "/usr/local/bin/uniq-core"
	unitPath     = "/etc/systemd/system/uniq-core.service"
)

// Unit is the systemd service. The service user has a real home (for the SSH
// key and the data folder) but no shell.
func Unit(cfgPath string) string {
	return `[Unit]
Description=Uniq: private AI cluster control (uniq-core)
After=network-online.target tailscaled.service
Wants=network-online.target

[Service]
User=` + UserName + `
WorkingDirectory=` + Home + `
Environment=UNIQ_DATA=` + Home + `/data
ExecStart=` + BinPath + ` serve -config ` + cfgPath + `
Restart=always
RestartSec=3
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
`
}

// NewToken is 24 random bytes, URL-safe (the app reads it from #token=...).
func NewToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// WriteConfig creates the Pi's uniq.json, or keeps the token and key of an
// existing one. It returns the token to put in the address.
func WriteConfig(path, dataDir, keyPath string) (token string, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	m := map[string]json.RawMessage{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &m); err != nil {
			return "", fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else {
		b, _ := json.Marshal(config.Default())
		json.Unmarshal(b, &m)
	}
	if v, ok := m["token"]; ok {
		json.Unmarshal(v, &token)
	}
	if token == "" {
		if token, err = NewToken(); err != nil {
			return "", err
		}
	}
	set := func(k string, v any) { m[k], _ = json.Marshal(v) }
	set("token", token)
	set("listen", Listen) // Tailscale Serve is the only way in, and it is on this machine
	set("dataDir", dataDir)
	set("role", "pi")
	set("backupDir", filepath.Join(filepath.Dir(dataDir), "backups"))
	if v, ok := m["sshKey"]; !ok || string(v) == `""` {
		set("sshKey", keyPath)
	}
	out, _ := json.MarshalIndent(m, "", "  ")
	return token, os.WriteFile(path, out, 0o600)
}

// Address is what to open: the tailnet name with the token in the hash.
func Address(dnsName string, httpsPort int, token string) string {
	a := "https://" + dnsName
	if httpsPort != 443 {
		a += ":" + strconv.Itoa(httpsPort)
	}
	return a + "/#token=" + token
}

// Install does everything. Run as root on the Pi. exe is the running binary.
func Install(exe string, httpsPort int, out io.Writer) (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("run it with sudo")
	}
	ts, err := exec.LookPath("tailscale")
	if err != nil {
		return "", errors.New("tailscale is not installed on this machine")
	}
	say := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }

	if _, err := user.Lookup(UserName); err != nil {
		say("creating the %s user", UserName)
		if o, err := exec.Command("useradd", "--system", "--create-home", "--home-dir", Home, "--shell", "/usr/sbin/nologin", UserName).CombinedOutput(); err != nil {
			return "", fmt.Errorf("useradd: %v %s", err, o)
		}
	}
	u, err := user.Lookup(UserName)
	if err != nil {
		return "", err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)

	say("installing %s", BinPath)
	if err := copyBin(exe, BinPath); err != nil {
		return "", err
	}
	keyPath := filepath.Join(Home, ".ssh", "uniq_ed25519")
	cfgPath := filepath.Join(Home, "uniq.json")
	dataDir := filepath.Join(Home, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	if _, _, err := setup.EnsureKey(keyPath); err != nil {
		return "", err
	}
	token, err := WriteConfig(cfgPath, dataDir, keyPath)
	if err != nil {
		return "", err
	}
	if err := chownAll(Home, uid, gid); err != nil {
		return "", err
	}
	if err := os.WriteFile(unitPath, []byte(Unit(cfgPath)), 0o644); err != nil {
		return "", err
	}
	for _, a := range [][]string{{"daemon-reload"}, {"enable", "--now", "uniq-core"}, {"restart", "uniq-core"}} {
		if o, err := exec.Command("systemctl", a...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("systemctl %s: %v %s", strings.Join(a, " "), err, o)
		}
	}
	if alreadyServed(ts, httpsPort) {
		// a rerun (upgrade) must not undo Funnel, which `tailscale serve` can reset
		say("already published on https port %d, leaving Tailscale as it is", httpsPort)
	} else {
		say("publishing on the tailnet (https port %d)", httpsPort)
		if o, err := exec.Command(ts, "serve", "--bg", fmt.Sprintf("--https=%d", httpsPort), "http://"+Listen).CombinedOutput(); err != nil {
			return "", fmt.Errorf("tailscale serve: %v\n%s\n(if %d is taken, for example by the phone relay, pass -https <other port>; HTTPS certificates must be on for the tailnet)", err, o, httpsPort)
		}
	}
	st, err := exec.Command(ts, "status", "--json").Output()
	if err != nil {
		return "", fmt.Errorf("tailscale status: %w", err)
	}
	name, err := relay.DNSName(st)
	if err != nil {
		return "", err
	}
	return Address(name, httpsPort, token), nil
}

func copyBin(src, dst string) error {
	if a, _ := filepath.EvalSymlinks(src); a == dst {
		return nil
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dst) // replaces a running binary safely
}

func chownAll(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}

// alreadyServed: Tailscale already proxies httpsPort to this uniq-core.
func alreadyServed(ts string, httpsPort int) bool {
	out, err := exec.Command(ts, "serve", "status").Output()
	if err != nil {
		return false
	}
	return servesPort(string(out), httpsPort)
}

// servesPort reads `tailscale serve status`: the block for the :port address
// whose handler proxies to uniq-core's listen address.
func servesPort(status string, httpsPort int) bool {
	inBlock := false
	p := ":" + strconv.Itoa(httpsPort)
	for _, l := range strings.Split(status, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "https://") {
			inBlock = strings.Contains(l, p+" ") || strings.HasSuffix(l, p)
			continue
		}
		if inBlock && strings.Contains(l, "proxy http://"+Listen) {
			return true
		}
	}
	return false
}
