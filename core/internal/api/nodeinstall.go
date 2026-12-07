package api

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"uniq/internal/nodeinstall"
	nodesetup "uniq/internal/setup"
)

// installState is the one node install that may run at a time. It runs in the
// background, so a refreshed page, a locked phone or a dropped Wi-Fi does not
// stop it; the page asks for the log again (GET /api/setup/node?from=N).
type installState struct {
	mu      sync.Mutex
	running bool
	node    string
	host    string
	lines   []string
	started time.Time
	ended   time.Time
	code    int
	err     string
}

const maxInstallLines = 5000

func (st *installState) add(l string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.lines) >= maxInstallLines {
		st.lines = append(st.lines[:0], st.lines[len(st.lines)/2:]...) // keep the newest half
	}
	st.lines = append(st.lines, l)
}

// setupNode: POST starts an install of a node (one-time password, never stored
// or logged); GET returns its progress. Only on the local handler, so it needs
// the token whenever it is reached from another machine.
func (s *Server) setupNode(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.installStatus(w, r)
		return
	}
	if !method(w, r, "POST") {
		return
	}
	var req struct {
		Node         string
		Host         string
		User         string
		Password     string
		Elevate      string
		RootPassword string
	}
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	info := nodesetup.GetInfo(s.Cfg, s.Exe)
	var command string
	for _, n := range info.Nodes {
		if n.Name == req.Node {
			command = n.Command
		}
	}
	if command == "" {
		jsonErr(w, 404, "no node called "+req.Node+" in the config")
		return
	}
	if info.PublicKey == "" {
		jsonErr(w, 409, "this uniq-core has no SSH key yet, so the node would not trust it")
		return
	}
	in := nodeinstall.Request{Host: req.Host, User: req.User, Password: req.Password, Elevate: req.Elevate, RootPassword: req.RootPassword, Command: command}
	if err := in.Validate(); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	st := &s.inst
	st.mu.Lock()
	if st.running {
		st.mu.Unlock()
		jsonErr(w, 409, "an install is already running ("+st.node+")")
		return
	}
	st.running, st.node, st.host, st.lines, st.started, st.ended, st.code, st.err = true, req.Node, in.Host, nil, time.Now(), time.Time{}, 0, ""
	st.mu.Unlock()

	go func() {
		// not tied to the request: a half-run setup script is safe to rerun, but there is no reason to cut it
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		defer cancel()
		code, err := nodeinstall.Run(ctx, in, s.Dialer, st.add)
		st.mu.Lock()
		st.running, st.ended, st.code = false, time.Now(), code
		if err != nil {
			st.err = err.Error()
		}
		st.mu.Unlock()
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "node": req.Node})
}

// installStatus returns the install log from line ?from=N on.
func (s *Server) installStatus(w http.ResponseWriter, r *http.Request) {
	from, _ := strconv.Atoi(r.URL.Query().Get("from"))
	st := &s.inst
	st.mu.Lock()
	defer st.mu.Unlock()
	if from < 0 || from > len(st.lines) {
		from = 0
	}
	out := map[string]any{
		"running": st.running, "node": st.node, "host": st.host,
		"lines": append([]string{}, st.lines[from:]...), "next": len(st.lines),
	}
	if st.node != "" && !st.running {
		out["done"], out["code"], out["error"], out["seconds"] = true, st.code, st.err, st.ended.Sub(st.started).Seconds()
	}
	writeJSON(w, 200, out)
}
