// Package api is uniq-core's HTTP API for the app (and for MCP servers on other
// machines). Streaming responses use server-sent events over fetch.
package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"uniq/internal/backup"
	"uniq/internal/chats"
	"uniq/internal/check"
	"uniq/internal/cluster"
	"uniq/internal/config"
	"uniq/internal/llm"
	"uniq/internal/memory"
	"uniq/internal/nodeinstall"
	"uniq/internal/phone"
	"uniq/internal/push"
	"uniq/internal/runner"
	"uniq/internal/safety"
	nodesetup "uniq/internal/setup"
	"uniq/internal/tasks"
)

type Server struct {
	Cfg     *config.Config
	Mem     memory.Backend
	Chats   *chats.Store
	Tasks   *tasks.Queue
	Cluster *cluster.Controller
	LLM     *llm.Client
	Exec    runner.Executor
	Gates   *safety.Gates
	Version string
	Build   string // CI build number ("dev" for local builds)
	// UI is the app page served at "/" (empty = no page); Files the home-screen
	// app files next to it (manifest.webmanifest, assets/icons/*).
	UI    []byte
	Files fs.FS
	// Exe is the running binary, for the MCP command shown in Settings.
	Exe string
	// Phone serves the app to a phone on the LAN (nil = not offered).
	Phone *phone.Manager

	// Push sends phone notifications (nil = off).
	Push *push.Manager

	// Dialer is how "install it for me" reaches a node (nil = real ssh); tests replace it.
	Dialer nodeinstall.Dialer

	hub     *hub
	answers answers
	inst    installState
}

func (s *Server) Init() {
	s.hub = newHub()
	if s.Gates == nil {
		s.Gates = safety.NewGates()
	}
}

// Publish sends an event to every open /api/events stream.
func (s *Server) Publish(typ string, data any) { s.hub.publish(typ, data) }

// Handler is the API for this machine (localhost, or anywhere with Cfg.Token).
func (s *Server) Handler() http.Handler { return s.guard(s.routes(true)) }

// PhoneHandler is what the phone listener on the LAN serves: the same app and
// API, but every API call needs the phone token, and phone settings stay local.
func (s *Server) PhoneHandler() http.Handler { return s.phoneGuard(s.routes(false)) }

func (s *Server) routes(local bool) *http.ServeMux {
	if s.hub == nil {
		s.Init()
	}
	m := http.NewServeMux()
	m.HandleFunc("/api/health", s.health)
	m.HandleFunc("/api/events", s.events)
	// memory
	m.HandleFunc("/api/memory", s.memory)
	m.HandleFunc("/api/memory/check", s.memoryCheck)
	m.HandleFunc("/api/memory/all", s.memoryAll)
	m.HandleFunc("/api/memory/forget", s.memoryForget)
	m.HandleFunc("/api/memory/graph", s.memoryGraph)
	m.HandleFunc("/api/memory/context", s.memoryContext)
	// chat + commands
	m.HandleFunc("/api/chat", s.chat)
	m.HandleFunc("/api/chat/stop", s.chatStop)
	m.HandleFunc("/api/chat/away", s.chatAway)
	m.HandleFunc("/api/push", s.pushInfo)
	m.HandleFunc("/api/classify", s.classify)
	m.HandleFunc("/api/run", s.run)
	m.HandleFunc("/api/root/request", s.rootRequest)
	m.HandleFunc("/api/root/yes", s.rootYes)
	m.HandleFunc("/api/root/no", s.rootNo)
	// chats
	m.HandleFunc("/api/chats", s.chatsPut)
	m.HandleFunc("/api/chats/search", s.chatsSearch)
	m.HandleFunc("/api/chats/delete", s.chatsDelete)
	// cluster
	m.HandleFunc("/api/cluster", s.clusterStatus)
	m.HandleFunc("/api/cluster/profile", s.clusterProfile)
	m.HandleFunc("/api/cluster/auto", s.clusterAuto)
	m.HandleFunc("/api/cluster/wake", s.clusterWake)
	// tasks
	m.HandleFunc("/api/tasks", s.tasks)
	m.HandleFunc("/api/tasks/cancel", s.tasksCancel)
	m.HandleFunc("/", s.page)
	if local {
		// only from this laptop: the ssh key, the phone token and turning access on
		m.HandleFunc("/api/setup", s.setupInfo)
		m.HandleFunc("/api/setup/node", s.setupNode)
		m.HandleFunc("/api/check", s.checkAll)
		m.HandleFunc("/api/phone", s.phoneInfo)
		m.HandleFunc("/api/phone/qr.png", s.phoneQR)
	}
	return m
}

// phoneGuard: the page is public (it holds no data); the API needs the token
// and the X-Uniq header, and only the page's own origin may call it.
func (s *Server) phoneGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Phone == nil || s.Phone.Token() == "" {
			http.Error(w, "phone access is off", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == backup.Path { // the Pi's nightly backup: its own token
			if !s.Phone.CheckBackup(r.Header.Get(backup.Header)) {
				jsonErr(w, http.StatusUnauthorized, "wrong backup token: run the Pi command from Settings → Phone again")
				return
			}
			s.serveBackup(w, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !s.Phone.AllowedOrigin(origin, r.Host) {
			jsonErr(w, http.StatusForbidden, "origin not allowed: "+origin)
			return
		}
		if r.URL.Path == "/api/health" {
			ok := s.Phone.CheckToken(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authKey{}, ok)))
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("X-Uniq") == "" {
			jsonErr(w, http.StatusForbidden, "missing X-Uniq header")
			return
		}
		if !s.Phone.CheckToken(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			jsonErr(w, http.StatusUnauthorized, "wrong or missing token: scan the QR code in Settings again")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) phoneInfo(w http.ResponseWriter, r *http.Request) {
	if s.Phone == nil {
		jsonErr(w, 404, "phone access is not available")
		return
	}
	if r.Method == http.MethodPost {
		var req struct {
			On, NewToken bool
			Remote       *string // set only when given
		}
		readJSON(r, &req)
		if req.Remote != nil {
			in, err := s.Phone.SetRemote(*req.Remote)
			if err != nil {
				jsonErr(w, 400, err.Error())
				return
			}
			writeJSON(w, 200, in)
			return
		}
		in, err := s.Phone.Set(req.On, req.NewToken)
		if err != nil {
			jsonErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, in)
		return
	}
	writeJSON(w, 200, s.Phone.Info())
}

func (s *Server) phoneQR(w http.ResponseWriter, r *http.Request) {
	if s.Phone == nil {
		http.NotFound(w, r)
		return
	}
	png, err := s.Phone.QR()
	if err != nil {
		jsonErr(w, 409, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(png)
}

// ---------------------------------------------------------------- security

var localOrigin = regexp.MustCompile(`^https?://(localhost|127\.0\.0\.1|\[::1\])(:\d+)?$`)

// guard: CORS for the app (file:// pages send Origin "null"), the custom
// X-Uniq header (forces a CORS preflight, so other web pages can't fire
// requests at uniq-core), the token, and a Host check against DNS rebinding.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		originOK := origin == "" || origin == "null" || origin == "file://" || localOrigin.MatchString(origin) || s.Cfg.Token != ""
		if origin != "" && originOK {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Uniq")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			if !originOK {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !originOK {
			jsonErr(w, http.StatusForbidden, "origin not allowed: "+origin)
			return
		}
		if s.Cfg.Token == "" {
			host := r.Host
			if h, _, err := net.SplitHostPort(r.Host); err == nil {
				host = h
			}
			if host != "localhost" && host != "127.0.0.1" && host != "::1" {
				jsonErr(w, http.StatusForbidden, "uniq-core only answers on localhost without a token")
				return
			}
		}
		// the page itself is static and public; only the API needs the header and token
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/api/health" && r.Header.Get("X-Uniq") == "" {
			jsonErr(w, http.StatusForbidden, "missing X-Uniq header")
			return
		}
		if s.Cfg.Token != "" && r.URL.Path != "/api/health" {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if tok == "" {
				tok = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(tok), []byte(s.Cfg.Token)) != 1 {
				jsonErr(w, http.StatusUnauthorized, "wrong or missing token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// page serves the app at "/".
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if p := r.URL.Path; s.Files != nil && (p == "/manifest.webmanifest" || p == "/sw.js" || strings.HasPrefix(p, "/assets/icons/")) {
		b, err := fs.ReadFile(s.Files, strings.TrimPrefix(p, "/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ct, cache := "image/png", "max-age=86400"
		switch {
		case strings.HasSuffix(p, ".webmanifest"):
			ct = "application/manifest+json"
		case p == "/sw.js":
			ct, cache = "text/javascript; charset=utf-8", "no-cache" // updates must reach the phone
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", cache)
		w.Write(b)
		return
	}
	if r.URL.Path != "/" && r.URL.Path != "/index.html" || len(s.UI) == 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Write(s.UI)
}

// setupInfo: the SSH public key and the command for each node (Settings → Setup).
func (s *Server) setupInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, nodesetup.GetInfo(s.Cfg, s.Exe))
}

// serveBackup zips the data folder for the Pi.
func (s *Server) serveBackup(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	if _, err := backup.Zip(s.Cfg.DataDir, &buf); err != nil {
		jsonErr(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Write(buf.Bytes())
	s.Phone.BackupDone(time.Now())
}

// checkAll is the Check button: every machine, what is broken, what fixes it.
func (s *Server) checkAll(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	d := check.Defaults()
	d.Exec = s.Exec
	if s.LLM != nil {
		d.LLM = s.LLM.Health
	}
	if st, err := nodesetup.ReadState(s.Cfg.DataDir); err == nil {
		d.MCP = func() (bool, string) { return st.MCP.Registered, st.MCP.Message }
	}
	if s.Phone != nil {
		in := s.Phone.Info()
		d.Remote, d.LastBackup = in.Remote, in.LastBackup
	}
	if s.Cfg.Role == "pi" && s.Cfg.BackupDir != "" {
		d.LastBackup = backup.Newest(s.Cfg.BackupDir)
	}
	if s.Cluster != nil {
		for _, m := range s.Cluster.Status().Models {
			d.Speeds = append(d.Speeds, check.Speed{Name: m.Name, TPS: m.TPS, Measured: m.Measured})
		}
		d.SpeedTest = s.speedTest
	}
	res := check.Run(r.Context(), s.Cfg, d)
	bad := 0
	for _, x := range res {
		if !x.OK {
			bad++
		}
	}
	writeJSON(w, 200, map[string]any{"results": res, "problems": bad})
}

// speedTest has the loaded model write about 40 tokens and records the speed.
func (s *Server) speedTest(ctx context.Context) (string, float64, string, error) {
	st := s.Cluster.Status()
	switch {
	case s.Cluster.Active():
		return "", 0, "an answer is being written", nil
	case st.Switching:
		return "", 0, "switching model", nil
	case !st.LlamaOK || st.Profile == "":
		return "", 0, "no model loaded (" + st.LlamaMsg + ")", nil
	}
	done := s.Cluster.Busy() // keeps a model switch from starting mid-test
	defer done()
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	msgs := []llm.Message{{Role: "user", Content: "Count from 1 to 40 in words, separated by commas. Nothing else."}}
	usage, err := s.LLM.Stream(ctx, llm.Request{Messages: msgs, MaxTokens: 48}, func(llm.Chunk) {})
	if err != nil {
		return st.Model, 0, "", err
	}
	if usage.TokensPerSecond <= 0 {
		return st.Model, 0, "", fmt.Errorf("the model server reported no speed")
	}
	s.Cluster.RecordSpeed(st.Profile, usage.TokensPerSecond)
	return st.Model, usage.TokensPerSecond, "", nil
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 8<<20))
	return dec.Decode(v)
}

func method(w http.ResponseWriter, r *http.Request, ms ...string) bool {
	for _, m := range ms {
		if r.Method == m {
			return true
		}
	}
	jsonErr(w, http.StatusMethodNotAllowed, "use "+strings.Join(ms, " or "))
	return false
}

// sse starts an event stream on w.
type sse struct {
	w  http.ResponseWriter
	f  http.Flusher
	mu sync.Mutex
}

func startSSE(w http.ResponseWriter) *sse {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	f, _ := w.(http.Flusher)
	s := &sse{w: w, f: f}
	if f != nil {
		f.Flush()
	}
	return s
}

func (s *sse) send(v any) {
	b, _ := json.Marshal(v)
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.w, "data: %s\n\n", b)
	if s.f != nil {
		s.f.Flush()
	}
}

// ---------------------------------------------------------------- events hub

type hub struct {
	mu   sync.Mutex
	subs map[chan []byte]bool
}

func newHub() *hub { return &hub{subs: map[chan []byte]bool{}} }

func (h *hub) publish(typ string, data any) {
	b, _ := json.Marshal(map[string]any{"type": typ, "data": data, "at": time.Now()})
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs {
		select {
		case c <- b:
		default: // slow client: drop rather than block everyone
		}
	}
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	c := make(chan []byte, 64)
	s.hub.mu.Lock()
	s.hub.subs[c] = true
	s.hub.mu.Unlock()
	defer func() { s.hub.mu.Lock(); delete(s.hub.subs, c); s.hub.mu.Unlock() }()
	st := startSSE(w)
	if s.Cluster != nil {
		st.send(map[string]any{"type": "cluster", "data": s.Cluster.Status()})
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case b := <-c:
			st.mu.Lock()
			fmt.Fprintf(w, "data: %s\n\n", b)
			if st.f != nil {
				st.f.Flush()
			}
			st.mu.Unlock()
		case <-ping.C:
			st.mu.Lock()
			fmt.Fprint(w, ": ping\n\n")
			if st.f != nil {
				st.f.Flush()
			}
			st.mu.Unlock()
		}
	}
}

// ---------------------------------------------------------------- health

// authKey marks whether a health check from the phone carried a valid token.
type authKey struct{}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	authorized := true
	if v, ok := r.Context().Value(authKey{}).(bool); ok {
		authorized = v
	} else if s.Cfg.Token != "" {
		authorized = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") == s.Cfg.Token
	}
	out := map[string]any{"ok": true, "name": "uniq-core", "version": s.Version, "build": s.Build, "tokenRequired": s.Cfg.Token != "", "authorized": authorized}
	if !authorized {
		writeJSON(w, 200, out) // say it is uniq-core, but nothing about the cluster
		return
	}
	if s.Cluster != nil {
		st := s.Cluster.Status()
		out["model"], out["profile"], out["llamaOk"] = st.Model, st.Profile, st.LlamaOK
	}
	writeJSON(w, 200, out)
}

// ---------------------------------------------------------------- memory

func (s *Server) memory(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		hits, err := s.Mem.Search(q.Get("q"), q.Get("subject"), q.Get("kind"), limit)
		if err != nil {
			jsonErr(w, 500, err.Error())
			return
		}
		if hits == nil {
			hits = []memory.Entry{}
		}
		writeJSON(w, 200, hits)
	case http.MethodPost:
		var req memory.SaveRequest
		if err := readJSON(r, &req); err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
		if req.Project == "" {
			req.Project = "uniq-app"
		}
		res, err := s.Mem.Save(req)
		if err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
		if res.Status == memory.Created || res.Status == memory.Updated {
			s.Publish("memory", res.Entry)
		}
		writeJSON(w, 200, res)
	default:
		method(w, r, "GET", "POST")
	}
}

func (s *Server) memoryCheck(w http.ResponseWriter, r *http.Request) {
	res, err := s.Mem.Check(r.URL.Query().Get("subject"), r.URL.Query().Get("key"))
	if err != nil {
		jsonErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) memoryAll(w http.ResponseWriter, r *http.Request) {
	all, err := s.Mem.All()
	if err != nil {
		jsonErr(w, 500, err.Error())
		return
	}
	if all == nil {
		all = []memory.Entry{}
	}
	writeJSON(w, 200, all)
}

func (s *Server) memoryForget(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	if err := s.Mem.Forget(req.ID); err != nil {
		jsonErr(w, 404, err.Error())
		return
	}
	s.Publish("memory-forget", req.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) memoryGraph(w http.ResponseWriter, r *http.Request) {
	all, err := s.Mem.All()
	if err != nil {
		jsonErr(w, 500, err.Error())
		return
	}
	nodes, links := memory.Graph(all)
	writeJSON(w, 200, map[string]any{"nodes": nodes, "links": links})
}

func (s *Server) memoryContext(w http.ResponseWriter, r *http.Request) {
	c, err := memory.Context(s.Mem, 0)
	if err != nil {
		jsonErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"context": c})
}

// ---------------------------------------------------------------- chat

// "save this" / "gem det her" and friends.
var saveTrigger = regexp.MustCompile(`(?i)\b(save this|remember this|remember that|save that|gem det her|gem dette|husk det her|husk det|husk at)\b[:,.!]?\s*`)

type chatReq struct {
	ChatID string `json:"chatId"`
	// AnswerID names the answer, so the page can come back to it (follow).
	AnswerID string        `json:"answerId"`
	Kind     string        `json:"kind"`
	Scope    string        `json:"scope"`
	Think    bool          `json:"think"`
	Messages []llm.Message `json:"messages"`
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req chatReq
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	// the page coming back to an answer it started (phone unlocked, window reopened)
	if req.AnswerID != "" {
		if a := s.answers.get(req.AnswerID); a != nil {
			s.follow(w, r, a)
			return
		}
		if len(req.Messages) == 0 {
			jsonErr(w, 404, "that answer is gone (uniq-core restarted)")
			return
		}
	}
	if len(req.Messages) == 0 {
		jsonErr(w, 400, "no messages")
		return
	}
	id := req.AnswerID
	if id == "" || len(id) > 64 {
		id = newAnswerID()
	}
	a := &answer{id: id, chatID: req.ChatID, kind: req.Kind, wake: make(chan struct{})}
	// its own clock: the answer goes on when the page goes away
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	a.cancel = cancel
	s.answers.put(a)
	go s.generate(ctx, a, req)
	s.follow(w, r, a)
}

// ---------------------------------------------------------------- commands

type runReq struct {
	Command     string   `json:"command"`
	Machine     string   `json:"machine"`
	Mode        string   `json:"mode"`
	Approved    bool     `json:"approved"`
	Gate        string   `json:"gate"`
	Scope       string   `json:"scope"`
	Pentest     bool     `json:"pentest"`
	AllowAlways []string `json:"allowAlways"`
}

type decision struct {
	Allowed bool           `json:"allowed"`
	Need    string         `json:"need,omitempty"` // "approval", "root", ""
	Reason  string         `json:"reason,omitempty"`
	Verdict safety.Result  `json:"verdict"`
	Target  string         `json:"target"`
	Scope   map[string]any `json:"scope,omitempty"`
}

// decide applies safety, root gate and pentest scope. It never runs anything.
func (s *Server) decide(req runReq, consume bool) decision {
	v := safety.Classify(req.Command, safety.Options{Mode: req.Mode, AllowAlways: req.AllowAlways})
	d := decision{Verdict: v, Target: s.target(req.Machine)}
	if d.Target == "" {
		d.Reason = "unknown machine " + req.Machine + " (or it has no ssh target in uniq.json)"
		return d
	}
	if v.Verdict == safety.Block {
		d.Reason = "On the never-run list: " + strings.Join(v.Reasons, "; ")
		return d
	}
	if req.Pentest {
		ok, ask, why := safety.ScopeCheck(req.Command, req.Scope)
		d.Scope = map[string]any{"ok": ok, "needsApproval": ask, "reason": why}
		if !ok {
			d.Reason = why
			return d
		}
		if ask && v.Verdict == safety.Run {
			v.Verdict = safety.Ask
			v.Reasons = append(v.Reasons, why)
			d.Verdict = v
		}
	}
	switch v.Verdict {
	case safety.RootConfirm:
		if req.Gate == "" {
			d.Need, d.Reason = "root", "Touches the protected root: needs two yeses in two separate menus"
			return d
		}
		var ok bool
		if consume {
			ok = s.Gates.Consume(req.Gate, req.Command, time.Now())
		} else if g := s.Gates.Get(req.Gate); g != nil {
			ok = g.Step == 2 && !g.Used && g.Command == strings.TrimSpace(req.Command)
		}
		if !ok {
			d.Need, d.Reason = "root", "Root confirmation missing, expired, already used or for a different command"
			return d
		}
	case safety.Ask:
		if !req.Approved {
			d.Need, d.Reason = "approval", strings.Join(v.Reasons, "; ")
			return d
		}
	}
	d.Allowed = true
	return d
}

func (s *Server) target(machine string) string {
	switch machine {
	case "", "local", "mgmt", "here":
		return "local"
	}
	if n := s.Cfg.Node(machine); n != nil && n.SSH != "" {
		return n.SSH
	}
	return ""
}

// classify answers "what would happen" without running anything.
func (s *Server) classify(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req runReq
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, s.decide(req, false))
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req runReq
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	d := s.decide(req, true)
	if !d.Allowed {
		writeJSON(w, http.StatusForbidden, d)
		return
	}
	st := startSSE(w)
	st.send(map[string]any{"type": "start", "target": d.Target, "verdict": d.Verdict})
	ctx, cancel := context.WithTimeout(r.Context(), s.Cfg.CommandTimeout.Duration)
	defer cancel()
	start := time.Now()
	code, err := s.Exec.Run(ctx, d.Target, req.Command, func(l runner.Line) {
		st.send(map[string]any{"type": "line", "stream": l.Stream, "text": l.Text})
	})
	ev := map[string]any{"type": "exit", "code": code, "seconds": time.Since(start).Seconds()}
	if err != nil {
		ev["error"] = err.Error()
		if ctx.Err() == context.DeadlineExceeded {
			ev["error"] = "timed out after " + s.Cfg.CommandTimeout.Duration.String()
		}
	}
	st.send(ev)
}

func (s *Server) rootRequest(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ Command string }
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Command) == "" {
		jsonErr(w, 400, "command required")
		return
	}
	if v := safety.Classify(req.Command, safety.Options{Mode: "bypass"}); v.Verdict != safety.RootConfirm {
		jsonErr(w, 400, "that command does not touch the protected root (verdict "+v.Verdict+")")
		return
	}
	g := s.Gates.Open(req.Command, time.Now())
	writeJSON(w, 200, map[string]any{"id": g.ID, "step": g.Step, "expiresIn": safety.GateTTL.Seconds()})
}

func (s *Server) rootYes(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ ID, Menu string }
	if err := readJSON(r, &req); err != nil || req.Menu == "" {
		jsonErr(w, 400, "id and menu required")
		return
	}
	g := s.Gates.Get(req.ID)
	if g == nil {
		jsonErr(w, 404, "no such root request")
		return
	}
	step := s.Gates.Yes(req.ID, req.Menu, time.Now())
	writeJSON(w, 200, map[string]any{"id": g.ID, "step": step, "granted": step == 2})
}

func (s *Server) rootNo(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ ID string }
	readJSON(r, &req)
	s.Gates.No(req.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- chats

func (s *Server) chatsPut(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.Chats.List())
	case http.MethodPut, http.MethodPost:
		var c chats.Chat
		if err := readJSON(r, &c); err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
		if err := s.Chats.Put(c); err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		method(w, r, "GET", "PUT")
	}
}

func (s *Server) chatsSearch(w http.ResponseWriter, r *http.Request) {
	hits := s.Chats.Search(r.URL.Query().Get("q"), 30)
	if hits == nil {
		hits = []chats.Hit{}
	}
	writeJSON(w, 200, hits)
}

func (s *Server) chatsDelete(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ ID string }
	readJSON(r, &req)
	s.Chats.Delete(req.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- cluster

func (s *Server) clusterStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Cluster.Status())
}

func (s *Server) clusterProfile(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ Profile string }
	readJSON(r, &req)
	if err := s.Cluster.SetManual(req.Profile); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	go s.Cluster.Tick(context.Background())
	writeJSON(w, 200, s.Cluster.Status())
}

func (s *Server) clusterAuto(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ On bool }
	readJSON(r, &req)
	s.Cluster.SetAuto(req.On)
	go s.Cluster.Tick(context.Background())
	writeJSON(w, 200, s.Cluster.Status())
}

func (s *Server) clusterWake(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ Node string }
	readJSON(r, &req)
	if err := s.Cluster.Wake(req.Node); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Magic packet sent to " + req.Node})
}

// ---------------------------------------------------------------- tasks

func (s *Server) tasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.Tasks.List())
	case http.MethodPost:
		var t tasks.Task
		if err := readJSON(r, &t); err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
		if t.Kind == "command" {
			// Nobody is watching a queued command, so it may only be something
			// Auto mode would run without asking.
			d := s.decide(runReq{Command: t.Command, Machine: t.Machine, Mode: "auto"}, false)
			if !d.Allowed {
				reason := d.Reason
				if d.Need != "" {
					reason = "Queued commands can't wait for an approval: " + reason + ". Run it from a chat instead."
				}
				jsonErr(w, 403, reason)
				return
			}
		}
		t2, err := s.Tasks.Add(t)
		if err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, t2)
	default:
		method(w, r, "GET", "POST")
	}
}

func (s *Server) tasksCancel(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ ID string }
	readJSON(r, &req)
	if err := s.Tasks.Cancel(req.ID); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// TaskWorker runs queued jobs: prompts go to the model, commands to the executor.
func (s *Server) TaskWorker(ctx context.Context, t tasks.Task, add func(string)) error {
	switch t.Kind {
	case "prompt":
		memN, _ := s.memoryLimit()
		ctxText, _ := memory.Context(s.Mem, memN)
		msgs := []llm.Message{{Role: "system", Content: systemPrompt(s.Cfg.SystemPrompt, "chat", "", ctxText, "")}, {Role: "user", Content: t.Prompt}}
		if s.Cluster != nil {
			done := s.Cluster.Busy()
			defer done()
		}
		_, err := s.LLM.Stream(ctx, llm.Request{Messages: msgs}, func(c llm.Chunk) {
			if c.Type == "token" {
				add(c.Text)
			}
		})
		return err
	case "command":
		d := s.decide(runReq{Command: t.Command, Machine: t.Machine, Mode: "auto"}, false)
		if !d.Allowed {
			return fmt.Errorf("not allowed any more: %s", d.Reason)
		}
		ctx, cancel := context.WithTimeout(ctx, s.Cfg.CommandTimeout.Duration)
		defer cancel()
		code, err := s.Exec.Run(ctx, d.Target, t.Command, func(l runner.Line) { add(l.Text + "\n") })
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("exit code %d", code)
		}
		return nil
	}
	return fmt.Errorf("unknown task kind %s", t.Kind)
}
