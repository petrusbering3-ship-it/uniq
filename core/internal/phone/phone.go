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
}

type Info struct {
	On    bool     `json:"on"`
	URL   string   `json:"url"`   // what the QR code holds (address + token)
	Addr  string   `json:"addr"`  // address without the token
	IPs   []string `json:"ips"`   // this machine's LAN addresses
	Port  int      `json:"port"`  //
	Error string   `json:"error"` // why it is not listening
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
	b, _ := json.MarshalIndent(m.s, "", "  ")
	m.mu.Unlock()
	os.MkdirAll(m.DataDir, 0o755)
	if err := os.WriteFile(m.file(), b, 0o600); err != nil {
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
		in.Addr = "http://" + net.JoinHostPort(in.IPs[0], strconv.Itoa(m.Port)) + "/"
		if m.s.On {
			in.URL = in.Addr + "#token=" + m.s.Token
		}
	} else if m.s.On {
		in.Error = "no LAN address found (is this laptop on Wi-Fi or Ethernet?)"
	}
	return in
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
