package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"uniq/internal/llm"
	"uniq/internal/memory"
	"uniq/internal/push"
	"uniq/internal/tasks"
)

// An answer is written on uniq-core, not in the page: when the phone locks or
// the window closes, the model keeps going, and the page picks the answer up
// again (follow) when it comes back. If nobody is watching when it finishes,
// the phone gets a notification.
type answer struct {
	id, chatID, kind string

	mu       sync.Mutex
	events   []map[string]any
	done     bool
	wake     chan struct{} // closed and replaced on every change
	watchers int
	away     bool // the page said it was hidden (phone locked, app in the background)
	cancel   context.CancelFunc
	ended    time.Time
}

func (a *answer) add(ev map[string]any) {
	a.mu.Lock()
	a.events = append(a.events, ev)
	close(a.wake)
	a.wake = make(chan struct{})
	a.mu.Unlock()
}

// finish ends the answer and says whether to notify the phone.
func (a *answer) finish() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done, a.ended = true, time.Now()
	close(a.wake)
	a.wake = make(chan struct{})
	return a.watchers == 0 || a.away
}

// text is the answer so far (tokens only).
func (a *answer) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var b strings.Builder
	for _, ev := range a.events {
		if ev["type"] == "token" {
			b.WriteString(ev["text"].(string))
		}
	}
	return b.String()
}

type answers struct {
	mu sync.Mutex
	m  map[string]*answer
}

func (as *answers) get(id string) *answer {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.m[id]
}

func (as *answers) put(a *answer) {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.m == nil {
		as.m = map[string]*answer{}
	}
	for id, x := range as.m { // finished answers are kept an hour, for a phone that comes back late
		x.mu.Lock()
		old := x.done && time.Since(x.ended) > time.Hour
		x.mu.Unlock()
		if old {
			delete(as.m, id)
		}
	}
	as.m[a.id] = a
}

func newAnswerID() string {
	b := make([]byte, 9)
	rand.Read(b)
	return "a" + hex.EncodeToString(b)
}

// generate writes the answer. It runs on its own, whoever is watching.
func (s *Server) generate(ctx context.Context, a *answer, req chatReq) {
	defer a.cancel()
	last := req.Messages[len(req.Messages)-1].Content

	// save-to-memory trigger
	if loc := saveTrigger.FindStringIndex(last); loc != nil {
		what := strings.TrimSpace(last[loc[1]:])
		if what == "" {
			what = strings.TrimSpace(last[:loc[0]])
		}
		if what == "" && len(req.Messages) >= 2 { // "save this" alone: save the previous answer
			what = req.Messages[len(req.Messages)-2].Content
		}
		if len(what) > 2000 {
			what = strings.ToValidUTF8(what[:2000], "") + "…"
		}
		if what != "" {
			res, err := s.Mem.Save(memory.SaveRequest{Kind: memory.Note, Subject: "chat", Value: what, Project: "uniq-app", Tags: []string{req.Kind}})
			if err == nil {
				a.add(map[string]any{"type": "memory", "entry": res.Entry})
				s.Publish("memory", res.Entry)
			}
		}
	}

	memN, relN := s.memoryLimit()
	ctxText, _ := memory.Context(s.Mem, memN)
	var related []string
	if hits, err := s.Mem.Search(last, "", memory.Note, relN); err == nil {
		for _, h := range hits {
			related = append(related, "- "+h.Value)
		}
	}
	if s.Chats != nil && relN > 3 {
		for _, h := range s.Chats.Search(last, 4) {
			if h.ChatID != req.ChatID && h.Score >= 2 {
				related = append(related, "- from old chat \""+h.Title+"\": "+h.Snippet)
			}
		}
	}
	msgs := append([]llm.Message{{Role: "system", Content: systemPrompt(s.Cfg.SystemPrompt, req.Kind, req.Scope, ctxText, strings.Join(related, "\n"))}}, req.Messages...)

	if s.Cluster != nil {
		done := s.Cluster.Busy()
		defer done()
	}
	start := time.Now()
	usage, err := s.LLM.Stream(ctx, llm.Request{Messages: msgs, Think: req.Think}, func(c llm.Chunk) {
		a.add(map[string]any{"type": c.Type, "text": c.Text})
	})
	stopped := ctx.Err() == context.Canceled
	switch {
	case stopped:
		a.add(map[string]any{"type": "done", "stopped": true})
	case err != nil:
		a.add(map[string]any{"type": "error", "error": err.Error()})
	default:
		model := ""
		if s.Cluster != nil {
			cs := s.Cluster.Status()
			model = cs.Model
			if usage.CompletionTokens >= 20 { // short replies say little about speed
				s.Cluster.RecordSpeed(cs.Profile, usage.TokensPerSecond)
			}
		}
		a.add(map[string]any{"type": "done", "usage": usage, "model": model, "seconds": time.Since(start).Seconds()})
	}
	if a.finish() && !stopped {
		s.notifyAnswer(a, err)
	}
}

func (s *Server) notifyAnswer(a *answer, err error) {
	if s.Push == nil || s.Push.Count() == 0 {
		return
	}
	n := push.Notification{Title: "Uniq answered", Body: preview(a.text(), 140), Tag: a.chatID}
	if err != nil {
		n.Title, n.Body = "Uniq could not answer", preview(err.Error(), 140)
	}
	if a.chatID != "" {
		route := "chat"
		if a.kind == "pentest" {
			route = "pentest"
		}
		n.URL = "/#/" + route + "/" + a.chatID
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := s.Push.Send(ctx, n); err != nil {
			log.Printf("push: %v", err)
		}
	}()
}

// NotifyTask tells the phone a queued job is finished.
func (s *Server) NotifyTask(t tasks.Task) {
	if s.Push == nil || s.Push.Count() == 0 || (t.Status != tasks.Done && t.Status != tasks.Failed) {
		return
	}
	n := push.Notification{Title: "Task done: " + preview(t.Title, 60), Body: preview(t.Output, 140), URL: "/#/tasks", Tag: t.ID}
	if t.Status == tasks.Failed {
		n.Title, n.Body = "Task failed: "+preview(t.Title, 60), preview(t.Error, 140)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := s.Push.Send(ctx, n); err != nil {
			log.Printf("push: %v", err)
		}
	}()
}

func preview(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "…"
	}
	if s == "" {
		s = "(no text)"
	}
	return s
}

// follow streams an answer from the start: everything so far, then live.
func (s *Server) follow(w http.ResponseWriter, r *http.Request, a *answer) {
	st := startSSE(w)
	st.send(map[string]any{"type": "answer", "id": a.id})
	a.mu.Lock()
	a.watchers++
	a.away = false
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.watchers--
		a.mu.Unlock()
	}()
	from := 0
	for {
		a.mu.Lock()
		evs, done, wake := a.events[from:len(a.events):len(a.events)], a.done, a.wake
		a.mu.Unlock()
		for _, ev := range evs {
			st.send(ev)
		}
		from += len(evs)
		if done {
			return
		}
		select {
		case <-wake:
		case <-r.Context().Done():
			return
		}
	}
}

// chatControl: POST /api/chat/stop {id} and /api/chat/away {id, away}.
func (s *Server) chatStop(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct{ ID string }
	readJSON(r, &req)
	if a := s.answers.get(req.ID); a != nil {
		a.cancel()
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) chatAway(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	var req struct {
		ID   string
		Away bool
	}
	readJSON(r, &req)
	if a := s.answers.get(req.ID); a != nil {
		a.mu.Lock()
		a.away = req.Away
		a.mu.Unlock()
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// pushInfo: GET the key and count; POST subscribe / unsubscribe / test.
func (s *Server) pushInfo(w http.ResponseWriter, r *http.Request) {
	if s.Push == nil {
		jsonErr(w, 404, "notifications are not available")
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"key": s.Push.PublicKey(), "phones": s.Push.Count()})
		return
	}
	if !method(w, r, "POST") {
		return
	}
	var req struct {
		Action string            `json:"action"` // subscribe, unsubscribe, test
		Sub    push.Subscription `json:"subscription"`
	}
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, 400, err.Error())
		return
	}
	switch req.Action {
	case "subscribe":
		if err := s.Push.Subscribe(req.Sub); err != nil {
			jsonErr(w, 400, err.Error())
			return
		}
	case "unsubscribe":
		s.Push.Unsubscribe(req.Sub.Endpoint)
	case "test":
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		n, err := s.Push.Send(ctx, push.Notification{Title: "Uniq", Body: "Notifications work. You'll get one when an answer is ready.", URL: "/#/settings", Tag: "test"})
		if err != nil && n == 0 {
			jsonErr(w, 502, err.Error())
			return
		}
	default:
		jsonErr(w, 400, "action: subscribe, unsubscribe or test")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "phones": s.Push.Count()})
}
