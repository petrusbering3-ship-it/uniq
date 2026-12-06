// Package phone lets a phone on the home Wi-Fi use Uniq. When it is on,
// uniq-core also listens on the LAN (port 7778 by default) and every API call
// from there needs a random token. The phone gets the address and the token in
// one QR code, so nothing is typed.
package phone

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"
)

const DefaultPort = 7778

type saved struct {
	On    bool   `json:"on"`
	Token string `json:"token"`
	// Remote is the https address the Pi serves Uniq on through Tailscale
	// (uniq-core relay install), e.g. https://pi.tail1234.ts.net:8443.
	Remote string `json:"remote,omitempty"`
	// Backup is the token the Pi uses to fetch the nightly backup.
	Backup     string    `json:"backupToken,omitempty"`
	LastBackup time.Time `json:"lastBackup,omitempty"`
}

type Info struct {
	On     bool   `json:"on"`
	URL    string `json:"url"`    // what the QR code holds (address + token)
	Addr   string `json:"addr"`   // address without the token
	Remote string `json:"remote"` // Tailscale address through the Pi ("" = home Wi-Fi only)
	Local  string `json:"local"`  // home Wi-Fi address
	// PiCmd sets up the relay on the always-on Pi (one paste, picks the Pi's CPU type).
	PiCmd string   `json:"piCommand"`
	IPs   []string `json:"ips"`   // this machine's LAN addresses
	Port  int      `json:"port"`  //
	Error string   `json:"error"` // why it is not listening
	// LastBackup: when the Pi last fetched a backup (zero = never).
	LastBackup time.Time `json:"lastBackup,omitempty"`
}

// Manager owns the LAN listener. Handler is what it serves (the API with a
// token check in front, see api.Server.PhoneHandler).
type Manager struct {
	DataDir string
	Port    int
	Handler http.Handler
	// IPs lists this machine's LAN addresses (tests replace it).
	IPs func() []string

	mu   sync.Mutex
	s    saved
	srv  *http.Server
	err  string
	base context.Context
}

func New(dataDir string) *Manager {
	m := &Manager{DataDir: dataDir, Port: DefaultPort, IPs: LANIPs}
	b, err := os.ReadFile(m.file())
	if err == nil {
		json.Unmarshal(b, &m.s)
	}
	return m
}

func (m *Manager) file() string { return filepath.Join(m.DataDir, "phone.json") }

// Token is the current token ("" when phone access is off).
func (m *Manager) Token() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.s.On {
		return ""
	}
	return m.s.Token
}

// CheckToken compares in constant time.
func (m *Manager) CheckToken(t string) bool {
	want := m.Token()
	return want != "" && subtle.ConstantTimeCompare([]byte(t), []byte(want)) == 1
}

// Start listens if phone access was left on. Stops with ctx.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	m.base = ctx
	on := m.s.On
	m.mu.Unlock()
	if on {
		m.listen()
	}
	go func() {
		<-ctx.Done()
		m.stop()
	}()
}

// Set turns phone access on or off. rotate makes a new token, so old QR codes
// and phones stop working.
func (m *Manager) Set(on, rotate bool) (Info, error) {
	m.mu.Lock()
	if on && (m.s.Token == "" || rotate) {
		m.s.Token = newToken()
	}
	m.s.On = on
	err := m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return m.Info(), err
	}
	m.stop()
	if on {
		m.listen()
	}
	return m.Info(), nil
}

func (m *Manager) listen() {
	m.mu.Lock()
	defer m.mu.Unlock()
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(m.Port))
	if err != nil {
		m.err = err.Error()
		log.Printf("phone: %v", err)
		return
	}
	m.err = ""
	m.srv = &http.Server{Handler: m.Handler, ReadHeaderTimeout: 10 * time.Second}
	go m.srv.Serve(ln)
	log.Printf("phone access on :%d", m.Port)
}

func (m *Manager) stop() {
	m.mu.Lock()
	srv := m.srv
	m.srv = nil
	m.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}
}

func (m *Manager) Info() Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := Info{On: m.s.On, Port: m.Port, IPs: m.IPs(), Error: m.err}
	if m.s.On && m.srv == nil && in.Error == "" {
		in.Error = "not listening"
	}
	if len(in.IPs) > 0 {
		in.Local = "http://" + net.JoinHostPort(in.IPs[0], strconv.Itoa(m.Port)) + "/"
	}
	in.Remote, in.LastBackup = m.s.Remote, m.s.LastBackup
	if len(in.IPs) > 0 {
		if m.s.Backup == "" {
			m.s.Backup = newToken()
			m.saveLocked()
		}
		in.PiCmd = PiCommand(in.IPs[0], m.s.Backup)
	}
	// The Tailscale address works at home and away, and is https (mic, notifications).
	in.Addr = in.Local
	if in.Remote != "" {
		in.Addr = in.Remote + "/"
	}
	switch {
	case in.Addr == "" && m.s.On:
		in.Error = "no LAN address found (is this laptop on Wi-Fi or Ethernet?)"
	case in.Addr != "" && m.s.On:
		// ?t= rather than #: a home-screen web app on iOS starts from the address it
		// was added from, and has its own storage, so the token must stay in it.
		in.URL = in.Addr + "?t=" + m.s.Token + "#/"
	}
	return in
}

// PiCommand downloads uniq-core for the Pi's CPU from the latest release and
// installs the relay pointing at this laptop, with the nightly backup.
func PiCommand(laptopIP, backupToken string) string {
	return `a=$(uname -m); case $a in aarch64) a=arm64;; armv*) a=armv6;; x86_64) a=amd64;; esac; ` +
		`curl -fsSL -o /tmp/uniq-core https://github.com/petrusbering3-ship-it/uniq/releases/latest/download/uniq-core-linux-$a && ` +
		`sudo install -m 755 /tmp/uniq-core /usr/local/bin/uniq-core && sudo uniq-core relay install -to ` + laptopIP + ` -backup-token ` + backupToken
}

// SetRemote saves the Tailscale address ("" = none). Only https addresses.
func (m *Manager) SetRemote(remote string) (Info, error) {
	remote = strings.TrimRight(strings.TrimSpace(remote), "/")
	if remote != "" {
		u, err := url.Parse(remote)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" {
			return m.Info(), errors.New("use the https address the Pi printed, like https://pi.tail1234.ts.net:8443")
		}
		// as a browser writes it in Origin: lower case, no default port
		remote = "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	}
	m.mu.Lock()
	m.s.Remote = remote
	err := m.saveLocked()
	m.mu.Unlock()
	return m.Info(), err
}

// CheckBackup compares the Pi's backup token in constant time.
func (m *Manager) CheckBackup(t string) bool {
	m.mu.Lock()
	want := m.s.Backup
	m.mu.Unlock()
	return want != "" && subtle.ConstantTimeCompare([]byte(t), []byte(want)) == 1
}

// BackupDone records that the Pi fetched a backup now.
func (m *Manager) BackupDone(at time.Time) {
	m.mu.Lock()
	m.s.LastBackup = at
	m.saveLocked()
	m.mu.Unlock()
}

// saveLocked writes phone.json; m.mu must be held, so concurrent Set and
// SetRemote calls cannot write an older snapshot over a newer one.
func (m *Manager) saveLocked() error {
	b, _ := json.MarshalIndent(m.s, "", "  ")
	os.MkdirAll(m.DataDir, 0o755)
	return os.WriteFile(m.file(), b, 0o600)
}

// AllowedOrigin: the page's own origin, or the Tailscale address.
// X-Forwarded-Host is not trusted: any device on the LAN can send it, and the
// relay keeps the original Host anyway.
func (m *Manager) AllowedOrigin(origin, host string) bool {
	m.mu.Lock()
	remote := m.s.Remote
	m.mu.Unlock()
	if remote != "" && origin == remote {
		return true
	}
	return host != "" && (origin == "http://"+host || origin == "https://"+host)
}

// QR is a PNG of the link (address + token).
func (m *Manager) QR() ([]byte, error) {
	in := m.Info()
	if in.URL == "" {
		return nil, errors.New("phone access is off")
	}
	c, err := qr.Encode(in.URL, qr.M)
	if err != nil {
		return nil, err
	}
	c.Scale = 8
	return c.PNG(), nil
}

func newToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("phone: no randomness: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// LANIPs returns private IPv4 addresses of interfaces that are up, home
// networks (192.168.x.x) first. UNIQ_LAN_IP picks the address by hand (when
// the laptop has several adapters and the wrong one comes first).
func LANIPs() []string {
	if ip := strings.TrimSpace(os.Getenv("UNIQ_LAN_IP")); net.ParseIP(ip) != nil {
		return []string{ip}
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(i.Name)
		if strings.Contains(name, "docker") || strings.Contains(name, "vethernet") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "veth") {
			continue // virtual switches, not the home network
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || !ipn.IP.IsPrivate() {
				continue
			}
			out = append(out, ipn.IP.String())
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		return strings.HasPrefix(out[a], "192.168.") && !strings.HasPrefix(out[b], "192.168.")
	})
	return out
}
