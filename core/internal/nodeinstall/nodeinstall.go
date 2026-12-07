// Package nodeinstall runs a node's setup command from uniq-core, so a fresh
// Debian box can be set up from the web page instead of by hand. It logs in with
// a one-time password, becomes root (sudo or su), runs the command and streams
// the output. The passwords live in memory for the duration of the call only:
// they are never logged, stored or echoed back.
package nodeinstall

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Request describes one node install.
type Request struct {
	Host     string // address or name, e.g. 192.168.1.40 or box.local
	Port     int    // default 22
	User     string // the login made during the Debian install
	Password string // that user's password
	// Elevate is how to become root: "sudo" (default: the user's own password),
	// "su" (root's password, in RootPassword) or "none" (the user is root).
	Elevate      string
	RootPassword string
	Command      string // the node's setup command (from setup.NodeCommands)
}

// Validate checks the request before anything connects.
func (r *Request) Validate() error {
	r.Host = strings.TrimSpace(r.Host)
	r.User = strings.TrimSpace(r.User)
	if r.Host == "" || strings.ContainsAny(r.Host, " \t\r\n/;|&$`'\"") {
		return errors.New("give the machine's address, e.g. 192.168.1.40")
	}
	if r.User == "" || strings.ContainsAny(r.User, " \t\r\n/;|&$`'\"") {
		return errors.New("give the user name from the Debian install")
	}
	if r.Password == "" {
		return errors.New("give that user's password")
	}
	if r.Port == 0 {
		r.Port = 22
	}
	switch r.Elevate {
	case "":
		r.Elevate = "sudo"
	case "sudo", "su", "none":
	default:
		return fmt.Errorf("unknown elevate mode %q", r.Elevate)
	}
	if r.Elevate == "su" && r.RootPassword == "" {
		return errors.New("su needs root's password")
	}
	if strings.TrimSpace(r.Command) == "" {
		return errors.New("no setup command")
	}
	return nil
}

// Dialer connects; replaced in tests.
type Dialer func(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error)

func dial(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// Run does the install and calls onLine for every output line. It returns the
// remote exit code.
func Run(ctx context.Context, r Request, dialer Dialer, onLine func(string)) (int, error) {
	if err := r.Validate(); err != nil {
		return -1, err
	}
	if dialer == nil {
		dialer = dial
	}
	cfg := &ssh.ClientConfig{
		User: r.User,
		Auth: []ssh.AuthMethod{ssh.Password(r.Password), ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
			out := make([]string, len(qs))
			for i := range out {
				out[i] = r.Password
			}
			return out, nil
		})},
		// A fresh machine on the home LAN has no known host key yet. Later logins
		// use the system ssh client, which pins it (accept-new).
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}
	cl, err := dialer(ctx, net.JoinHostPort(r.Host, fmt.Sprint(r.Port)), cfg)
	if err != nil {
		return -1, fmt.Errorf("could not log in to %s as %s: %w", r.Host, r.User, scrub(err, r))
	}
	defer cl.Close()
	sess, err := cl.NewSession()
	if err != nil {
		return -1, err
	}
	defer sess.Close()

	cmd, stdin := wrap(r)
	// su and sudo's prompt need a terminal; nothing else does.
	if r.Elevate == "su" {
		if err := sess.RequestPty("xterm", 40, 200, ssh.TerminalModes{ssh.ECHO: 0}); err != nil {
			return -1, err
		}
	}
	sess.Stdin = strings.NewReader(stdin)
	out, _ := sess.StdoutPipe()
	errp, _ := sess.StderrPipe()
	if err := sess.Start(cmd); err != nil {
		return -1, scrub(err, r)
	}
	done := make(chan struct{}, 2)
	pump := func(rd io.Reader) {
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			if t := clean(sc.Text(), r); t != "" {
				onLine(t)
			}
		}
		done <- struct{}{}
	}
	go pump(out)
	go pump(errp)
	waited := make(chan error, 1)
	go func() { waited <- sess.Wait() }()
	select {
	case err = <-waited:
	case <-ctx.Done():
		sess.Signal(ssh.SIGTERM)
		cl.Close()
		return -1, ctx.Err()
	}
	<-done
	<-done
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return ee.ExitStatus(), nil
	}
	if err != nil {
		return -1, scrub(err, r)
	}
	return 0, nil
}

// wrap builds the remote command line and what goes to its stdin.
func wrap(r Request) (cmd, stdin string) {
	script := "set -e\n" + r.Command + "\n"
	switch r.Elevate {
	case "none":
		return "bash -s", script
	case "su":
		// su reads root's password from the terminal, then the script follows on stdin
		return "su -c 'bash -s' -", r.RootPassword + "\n" + script
	default:
		return "sudo -S -p '' bash -s", r.Password + "\n" + script
	}
}

func clean(s string, r Request) string {
	s = strings.TrimRight(s, "\r")
	for _, p := range []string{r.Password, r.RootPassword} {
		if p != "" {
			s = strings.ReplaceAll(s, p, "••••")
		}
	}
	return s
}

func scrub(err error, r Request) error {
	return errors.New(clean(err.Error(), r))
}
