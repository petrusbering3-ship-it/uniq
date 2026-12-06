// Package relay runs on the always-on Pi. Tailscale Serve only proxies to
// services on the Pi itself, so the relay listens on 127.0.0.1 there and
// forwards to the laptop's phone listener; Serve puts https on top. The relay
// adds nothing and checks nothing: the laptop still demands the phone token.
package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	DefaultListen = "127.0.0.1:7779"
	DefaultHTTPS  = 8443 // not 443, so whatever the Pi already serves there stays
	unitPath      = "/etc/systemd/system/uniq-relay.service"
	envPath       = "/etc/uniq-relay.env" // the backup token, root-only
)

// Handler forwards everything to target (http://laptop:7778), streaming
// server-sent events as they come.
func Handler(target *url.URL) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			r.SetXForwarded()
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("relay: %v", err)
			http.Error(w, "Uniq on the laptop is not answering (is the laptop on, with Uniq in the tray and phone access on?)", http.StatusBadGateway)
		},
	}
}

// ParseTarget accepts laptop:7778, 192.168.1.20 or http://... (port 7778 by default).
func ParseTarget(s string) (*url.URL, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("give the laptop's address: -to 192.168.1.20")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" {
		return nil, fmt.Errorf("bad address %q", s)
	}
	if u.Port() == "" {
		u.Host = net.JoinHostPort(u.Hostname(), "7778")
	}
	u.Path, u.RawQuery, u.Fragment = "", "", ""
	return u, nil
}

// Run serves until ctx ends.
func Run(ctx context.Context, listen string, target *url.URL) error {
	hs := &http.Server{Addr: listen, Handler: Handler(target), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		hs.Shutdown(c)
	}()
	log.Printf("relay %s -> %s", listen, target)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Unit is the systemd service that keeps the relay running on the Pi. With
// backups, the token comes from envPath and copies go to /var/lib/uniq-relay.
func Unit(exe, listen string, target *url.URL, backups bool) string {
	extra := ""
	if backups {
		extra = "EnvironmentFile=" + envPath + "\nStateDirectory=uniq-relay\nStateDirectoryMode=0700\n"
	}
	return `[Unit]
Description=Uniq relay: Tailscale Serve -> Uniq on the laptop
After=network-online.target tailscaled.service
Wants=network-online.target

[Service]
ExecStart=` + exe + ` relay -listen ` + listen + ` -to ` + target.String() + `
Restart=always
RestartSec=3
DynamicUser=yes
` + extra + `
[Install]
WantedBy=multi-user.target
`
}

// Install sets up the relay service and Tailscale Serve, and returns the https
// address to paste into Uniq. Run as root on the Pi.
func Install(exe, listen string, target *url.URL, httpsPort int, backupToken string) (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("run it with sudo")
	}
	ts, err := exec.LookPath("tailscale")
	if err != nil {
		return "", errors.New("tailscale is not installed on this machine")
	}
	if backupToken != "" {
		if err := os.WriteFile(envPath, []byte("UNIQ_BACKUP_TOKEN="+backupToken+"\n"), 0o600); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(unitPath, []byte(Unit(exe, listen, target, backupToken != "")), 0o644); err != nil {
		return "", err
	}
	for _, a := range [][]string{{"daemon-reload"}, {"enable", "--now", "uniq-relay"}, {"restart", "uniq-relay"}} {
		if out, err := exec.Command("systemctl", a...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("systemctl %s: %v %s", strings.Join(a, " "), err, out)
		}
	}
	// --bg: Tailscale keeps serving it across reboots
	if out, err := exec.Command(ts, "serve", "--bg", fmt.Sprintf("--https=%d", httpsPort), "http://"+listen).CombinedOutput(); err != nil {
		return "", fmt.Errorf("tailscale serve: %v\n%s\n(HTTPS certificates must be on for the tailnet: the command above usually offers to turn them on)", err, out)
	}
	out, err := exec.Command(ts, "status", "--json").Output()
	if err != nil {
		return "", fmt.Errorf("tailscale status: %w", err)
	}
	name, err := DNSName(out)
	if err != nil {
		return "", err
	}
	addr := "https://" + name
	if httpsPort != 443 {
		addr += fmt.Sprintf(":%d", httpsPort)
	}
	return addr, nil
}

// DNSName reads this machine's tailnet name from `tailscale status --json`.
func DNSName(statusJSON []byte) (string, error) {
	var st struct {
		Self struct{ DNSName string }
	}
	if err := json.Unmarshal(statusJSON, &st); err != nil {
		return "", err
	}
	n := strings.TrimSuffix(st.Self.DNSName, ".")
	if n == "" {
		return "", errors.New("tailscale did not report this machine's name (is MagicDNS on?)")
	}
	return n, nil
}
