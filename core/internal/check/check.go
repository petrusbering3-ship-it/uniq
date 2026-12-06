// Package check is the Check button in Settings: one click tests every machine
// and says, in plain words, what is broken and what fixes it.
package check

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"uniq/internal/config"
	"uniq/internal/runner"
)

type Result struct {
	Machine string `json:"machine"` // node name, or "this laptop"
	What    string `json:"what"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail,omitempty"`
	Fix     string `json:"fix,omitempty"`
}

// Deps are the outside world; tests replace them.
type Deps struct {
	Lookup func(ctx context.Context, host string) error
	Dial   func(ctx context.Context, addr string) bool
	Exec   runner.Executor
	// LLM reports whether llama-server answers, and why not.
	LLM func(ctx context.Context) (bool, string)
	// Get fetches a URL and returns the HTTP status.
	Get func(ctx context.Context, url string) (int, error)
	// MCP: whether Claude Code has the shared memory (nil = not installed, skip).
	MCP func() (bool, string)
	// Remote is the Tailscale address through the Pi ("" = not set up).
	Remote string
}

func Defaults() Deps {
	return Deps{
		Lookup: func(ctx context.Context, host string) error {
			_, err := net.DefaultResolver.LookupHost(ctx, host)
			return err
		},
		Dial: func(ctx context.Context, addr string) bool {
			d := net.Dialer{Timeout: 2 * time.Second}
			c, err := d.DialContext(ctx, "tcp", addr)
			if err != nil {
				return false
			}
			c.Close()
			return true
		},
		Get: func(ctx context.Context, url string) (int, error) {
			req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
			if err != nil {
				return 0, err
			}
			r, err := http.DefaultClient.Do(req)
			if err != nil {
				return 0, err
			}
			r.Body.Close()
			return r.StatusCode, nil
		},
	}
}

// Run checks everything in parallel, at most about 15 seconds.
func Run(ctx context.Context, cfg *config.Config, d Deps) []Result {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var mu sync.Mutex
	var out []Result
	add := func(r Result) {
		mu.Lock()
		out = append(out, r)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	for _, n := range cfg.Nodes {
		wg.Add(1)
		go func(n config.Node) {
			defer wg.Done()
			for _, r := range node(ctx, cfg, n, d) {
				add(r)
			}
		}(n)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, r := range laptop(ctx, cfg, d) {
			add(r)
		}
	}()
	wg.Wait()
	// nodes in uniq.json order, each node's checks in the order they ran
	byMachine := map[string]int{}
	for i, n := range cfg.Nodes {
		byMachine[n.Name] = i
	}
	sort.SliceStable(out, func(a, b int) bool {
		ia, oka := byMachine[out[a].Machine]
		ib, okb := byMachine[out[b].Machine]
		if !oka {
			ia = len(cfg.Nodes)
		}
		if !okb {
			ib = len(cfg.Nodes)
		}
		return ia < ib
	})
	return out
}

func node(ctx context.Context, cfg *config.Config, n config.Node, d Deps) []Result {
	var rs []Result
	res := func(what string, ok bool, detail, fix string) {
		r := Result{Machine: n.Name, What: what, OK: ok}
		if !ok {
			r.Detail, r.Fix = detail, fix
		}
		rs = append(rs, r)
	}
	setupFix := "run its command from Settings → Setup on it."
	if err := d.Lookup(ctx, n.Host); err != nil {
		fix := "Turn it on and check it is on the home network. Not set up yet? Then " + setupFix
		if n.DualBoot {
			fix = "Boot it into Debian (it may be in Windows or off). Not set up yet? Then " + setupFix
		}
		res("found as "+n.Host, false, "no answer", fix)
		return rs
	}
	res("found as "+n.Host, true, "", "")

	sshOK := false
	if n.SSH == "" {
		res("SSH login", false, "no \"ssh\" for it in uniq.json", "Settings → Edit settings: add \"ssh\": \"uniq@"+n.Host+"\".")
	} else if d.Exec != nil {
		c, cancel := context.WithTimeout(ctx, 8*time.Second)
		out, code, err := runner.Capture(c, d.Exec, n.SSH, "echo uniq-ok")
		cancel()
		sshOK = err == nil && code == 0 && strings.Contains(out, "uniq-ok")
		detail := ""
		if !sshOK {
			detail = firstLine(out, err)
		}
		res("SSH login as "+n.SSH, sshOK, detail, "The key isn't trusted there yet: "+setupFix)
	}

	for _, p := range n.RPCPorts {
		what := fmt.Sprintf("model worker (port %d)", p)
		if len(n.RPCPorts) > 1 {
			if p == n.RPCPorts[0] {
				what += ", GPU"
			} else {
				what += ", RAM"
			}
		}
		res(what, d.Dial(ctx, net.JoinHostPort(n.Host, fmt.Sprint(p))), "not answering",
			fmt.Sprintf("Run the setup command on it again; it restarts the worker. Log: journalctl -u uniq-rpc@%d", p))
	}

	if n.Name != cfg.Head {
		return rs
	}
	if sshOK {
		c, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, code, err := runner.Capture(c, d.Exec, n.SSH, "sudo -n -l /usr/local/bin/uniq-switch")
		cancel()
		res("may switch models", err == nil && code == 0, "uniq-switch is not allowed with sudo", "Run its setup command again with --head.")
	}
	if d.LLM != nil {
		ok, why := d.LLM(ctx)
		detail := why
		fix := "Wait if it says loading (the first start downloads the model, 5-17 GB). Otherwise run its setup command again. Log: journalctl -u 'uniq-llama@*'"
		if ok {
			detail = ""
		}
		res("model server", ok, detail, fix)
	}
	return rs
}

func laptop(ctx context.Context, cfg *config.Config, d Deps) []Result {
	const me = "this laptop"
	var rs []Result
	if cfg.SSHKey == "" {
		rs = append(rs, Result{Machine: me, What: "SSH key", Detail: "none set", Fix: "Run uniq.exe and press Yes to install: it makes the key."})
	} else if _, err := os.Stat(cfg.SSHKey); err != nil {
		rs = append(rs, Result{Machine: me, What: "SSH key", Detail: cfg.SSHKey + " is missing", Fix: "Run uniq.exe install again: it makes a new key. Then run each node's setup command again."})
	} else {
		rs = append(rs, Result{Machine: me, What: "SSH key", OK: true, Detail: cfg.SSHKey})
	}
	if d.MCP != nil {
		ok, msg := d.MCP()
		r := Result{Machine: me, What: "Claude Code has the shared memory", OK: ok}
		if !ok {
			r.Detail, r.Fix = msg, "Install Claude Code, then run uniq.exe install again."
		}
		rs = append(rs, r)
	}
	if d.Remote != "" && d.Get != nil {
		code, err := d.Get(ctx, d.Remote+"/api/health")
		ok := err == nil && code == 200
		r := Result{Machine: me, What: "phone access through the Pi", OK: ok}
		if !ok {
			r.Detail = firstLine(fmt.Sprintf("status %d", code), err)
			r.Fix = "Check the Pi is on and in Tailscale, and phone access is on here. On the Pi: systemctl status uniq-relay"
		}
		rs = append(rs, r)
	}
	return rs
}

func firstLine(out string, err error) string {
	if err != nil {
		return err.Error()
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if len(l) > 160 {
				l = strings.ToValidUTF8(l[:160], "") + "…"
			}
			return l
		}
	}
	return "no answer"
}
