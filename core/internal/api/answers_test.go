package api

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"uniq/internal/llm"
	"uniq/internal/push"
)

// slowLlama writes "w0 w1 ... w9", one word per tick, until the request ends.
func slowLlama(tick time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			return
		}
		f := w.(http.Flusher)
		for i := 0; i < 10; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(tick):
			}
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": fmt.Sprintf("w%d ", i)}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
			f.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

// stream posts to /api/chat and returns events until stop says so.
func stream(t *testing.T, ctx context.Context, url string, body any, stop func(map[string]any) bool) []map[string]any {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", url+"/api/chat", strings.NewReader(string(b)))
	req.Host = "127.0.0.1"
	req.Header.Set("X-Uniq", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var evs []map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		l := sc.Text()
		if !strings.HasPrefix(l, "data: ") {
			continue
		}
		var ev map[string]any
		json.Unmarshal([]byte(l[6:]), &ev)
		evs = append(evs, ev)
		if stop != nil && stop(ev) {
			break
		}
	}
	return evs
}

func tokens(evs []map[string]any) string {
	var b strings.Builder
	for _, e := range evs {
		if e["type"] == "token" {
			b.WriteString(e["text"].(string))
		}
	}
	return b.String()
}

// fakePush is a push service that decrypts nothing, just counts and keeps the last body size.
func pushTo(t *testing.T, s *Server) *atomic.Int32 {
	var got atomic.Int32
	ps := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		w.WriteHeader(201)
	}))
	t.Cleanup(ps.Close)
	pm, err := push.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pm.Client = ps.Client()
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	var sub push.Subscription
	sub.Endpoint = ps.URL + "/phone"
	sub.Keys.P256dh = base64.RawURLEncoding.EncodeToString(ua.PublicKey().Bytes())
	sub.Keys.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	if err := pm.Subscribe(sub); err != nil {
		t.Fatal(err)
	}
	s.Push = pm
	return &got
}

func waitFor(t *testing.T, what string, ok func() bool) {
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for " + what)
}

// The phone locks mid-answer: the answer goes on, the phone gets a
// notification, and the page picks the whole answer up when it comes back.
func TestAnswerSurvivesThePageLeaving(t *testing.T) {
	ts, s, _ := setup(t)
	ll := slowLlama(15 * time.Millisecond)
	defer ll.Close()
	s.LLM = llm.New(ll.URL)
	pushed := pushTo(t, s)

	ctx, leave := context.WithCancel(context.Background())
	body := map[string]any{"chatId": "c1", "answerId": "a-lock", "kind": "chat", "messages": []llm.Message{{Role: "user", Content: "count"}}}
	first := stream(t, ctx, ts.URL, body, func(ev map[string]any) bool { return ev["type"] == "token" })
	leave() // the phone locks
	if first[0]["type"] != "answer" || first[0]["id"] != "a-lock" {
		t.Fatalf("first event %v", first[0])
	}
	waitFor(t, "the answer to finish", func() bool { a := s.answers.get("a-lock"); a.mu.Lock(); defer a.mu.Unlock(); return a.done })
	waitFor(t, "the notification", func() bool { return pushed.Load() == 1 })

	again := stream(t, context.Background(), ts.URL, map[string]any{"answerId": "a-lock"}, nil)
	if got := tokens(again); got != "w0 w1 w2 w3 w4 w5 w6 w7 w8 w9 " {
		t.Fatalf("picked up %q", got)
	}
	if again[len(again)-1]["type"] != "done" {
		t.Fatalf("last event %v", again[len(again)-1])
	}
}

func TestWatchedAnswerSendsNoNotification(t *testing.T) {
	ts, s, _ := setup(t)
	ll := slowLlama(time.Millisecond)
	defer ll.Close()
	s.LLM = llm.New(ll.URL)
	pushed := pushTo(t, s)
	evs := stream(t, context.Background(), ts.URL, map[string]any{"chatId": "c2", "messages": []llm.Message{{Role: "user", Content: "hi"}}}, nil)
	if tokens(evs) == "" || evs[len(evs)-1]["type"] != "done" {
		t.Fatalf("events %v", evs)
	}
	time.Sleep(50 * time.Millisecond)
	if pushed.Load() != 0 {
		t.Fatal("the page watched it to the end: no notification")
	}
}

func TestStopAndAway(t *testing.T) {
	ts, s, _ := setup(t)
	ll := slowLlama(20 * time.Millisecond)
	defer ll.Close()
	s.LLM = llm.New(ll.URL)
	pushed := pushTo(t, s)

	// away: still connected but hidden, so it notifies
	done := make(chan []map[string]any)
	go func() {
		done <- stream(t, context.Background(), ts.URL, map[string]any{"chatId": "c3", "answerId": "a-away", "messages": []llm.Message{{Role: "user", Content: "x"}}}, nil)
	}()
	waitFor(t, "the answer to start", func() bool { return s.answers.get("a-away") != nil })
	call(t, ts, "POST", "/api/chat/away", map[string]any{"id": "a-away", "away": true}, nil)
	<-done
	waitFor(t, "the notification", func() bool { return pushed.Load() == 1 })

	// stop: ends it, says stopped, no notification
	go func() {
		done <- stream(t, context.Background(), ts.URL, map[string]any{"chatId": "c4", "answerId": "a-stop", "messages": []llm.Message{{Role: "user", Content: "x"}}}, nil)
	}()
	waitFor(t, "the answer to start", func() bool { return s.answers.get("a-stop") != nil })
	call(t, ts, "POST", "/api/chat/stop", map[string]any{"id": "a-stop"}, nil)
	evs := <-done
	if last := evs[len(evs)-1]; last["type"] != "done" || last["stopped"] != true {
		t.Fatalf("last event %v", last)
	}
	time.Sleep(50 * time.Millisecond)
	if pushed.Load() != 1 {
		t.Fatalf("a stopped answer must not notify (%d)", pushed.Load())
	}
}

func TestFollowUnknownAnswer(t *testing.T) {
	ts, _, _ := setup(t)
	resp, _ := call(t, ts, "POST", "/api/chat", map[string]any{"answerId": "nope"}, nil)
	if resp.StatusCode != 404 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
