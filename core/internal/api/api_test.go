package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uniq/internal/chats"
	"uniq/internal/cluster"
	"uniq/internal/config"
	"uniq/internal/llm"
	"uniq/internal/memory"
	"uniq/internal/runner"
	"uniq/internal/tasks"
)

type fakeExec struct{ ran []string }

func (f *fakeExec) Run(ctx context.Context, target, command string, on func(runner.Line)) (int, error) {
	f.ran = append(f.ran, target+" $ "+command)
	on(runner.Line{Stream: "out", Text: "ran " + command})
	return 0, nil
}

// fake llama-server: echoes the system prompt length and the last message.
func fakeLlama(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			return
		}
		var req struct{ Messages []llm.Message }
		json.NewDecoder(r.Body).Decode(&req)
		sys := req.Messages[0].Content
		flag := "no-memory"
		if strings.Contains(sys, "i5-10400F") {
			flag = "has-memory"
		}
		for _, p := range []string{"<think>hmm</think>", "hello ", flag} {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": p}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func setup(t *testing.T) (*httptest.Server, *Server, *fakeExec) {
	dir := t.TempDir()
	ll := fakeLlama(t)
	t.Cleanup(ll.Close)
	cfg := config.Default()
	cfg.LlamaURL = ll.URL
	cfg.DataDir = dir
	mem, _ := memory.NewFileStore(filepath.Join(dir, "memory.json"))
	memory.ApplySeed(mem, "uniq")
	cs, _ := chats.Open(filepath.Join(dir, "chats.json"))
	ex := &fakeExec{}
	lc := llm.New(cfg.LlamaBase())
	s := &Server{Cfg: cfg, Mem: mem, Chats: cs, LLM: lc, Exec: ex, Cluster: cluster.New(cfg, lc, ex), Version: "test"}
	s.Init()
	q, _ := tasks.Open(filepath.Join(dir, "tasks.json"), s.TaskWorker)
	s.Tasks = q
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go q.Run(ctx)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s, ex
}

func call(t *testing.T, ts *httptest.Server, method, path string, body any, hdr map[string]string) (*http.Response, string) {
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req, _ := http.NewRequest(method, ts.URL+path, rd)
	req.Host = "127.0.0.1"
	req.Header.Set("X-Uniq", "1")
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		sb.WriteString(sc.Text() + "\n")
	}
	resp.Body.Close()
	return resp, sb.String()
}

func events(stream string) []map[string]any {
	var out []map[string]any
	for _, l := range strings.Split(stream, "\n") {
		if strings.HasPrefix(l, "data: ") {
			var m map[string]any
			json.Unmarshal([]byte(l[6:]), &m)
			out = append(out, m)
		}
	}
	return out
}

func TestGuard(t *testing.T) {
	ts, _, _ := setup(t)
	if r, _ := call(t, ts, "GET", "/api/memory/all", nil, map[string]string{"X-Uniq": ""}); r.StatusCode != 403 {
		t.Fatal("missing X-Uniq must be refused", r.StatusCode)
	}
	if r, _ := call(t, ts, "GET", "/api/memory/all", nil, map[string]string{"Origin": "https://evil.example"}); r.StatusCode != 403 {
		t.Fatal("foreign origin must be refused")
	}
	if r, _ := call(t, ts, "GET", "/api/memory/all", nil, map[string]string{"Origin": "null"}); r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Origin") != "null" {
		t.Fatal("file:// app (Origin null) must work")
	}
	req, _ := http.NewRequest("GET", ts.URL+"/api/memory/all", nil)
	req.Host = "attacker.example"
	req.Header.Set("X-Uniq", "1")
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 403 {
		t.Fatal("DNS rebinding Host must be refused")
	}
}

func TestChatStreamsWithMemoryAndSaves(t *testing.T) {
	ts, s, _ := setup(t)
	_, body := call(t, ts, "POST", "/api/chat", map[string]any{"kind": "chat", "messages": []llm.Message{{Role: "user", Content: "gem det her: routeren står i gangen"}}}, nil)
	ev := events(body)
	var types []string
	text := ""
	for _, e := range ev {
		types = append(types, e["type"].(string))
		if e["type"] == "token" {
			text += e["text"].(string)
		}
	}
	got := strings.Join(types, ",")
	if !strings.HasPrefix(got, "answer,memory,think,token") || !strings.HasSuffix(got, "done") {
		t.Fatalf("event order: %s", got)
	}
	if text != "hello has-memory" {
		t.Fatalf("memory context not in system prompt or tokens wrong: %q", text)
	}
	hits, _ := s.Mem.Search("routeren gangen", "", memory.Note, 5)
	if len(hits) != 1 || hits[0].Value != "routeren står i gangen" {
		t.Fatalf("note not saved: %+v", hits)
	}
}

func TestRunGates(t *testing.T) {
	ts, _, ex := setup(t)
	// never-run
	r, b := call(t, ts, "POST", "/api/run", map[string]any{"command": "mkfs.ext4 /dev/sda", "machine": "box", "mode": "bypass"}, nil)
	if r.StatusCode != 403 || !strings.Contains(b, "never-run") {
		t.Fatal("mkfs must be blocked", b)
	}
	// ask mode needs approval
	r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": "ls", "machine": "box", "mode": "ask"}, nil)
	if r.StatusCode != 403 {
		t.Fatal("ask mode without approval must be refused")
	}
	r, b = call(t, ts, "POST", "/api/run", map[string]any{"command": "ls", "machine": "box", "mode": "ask", "approved": true}, nil)
	if r.StatusCode != 200 || !strings.Contains(b, `"type":"exit"`) || ex.ran[len(ex.ran)-1] != "uniq@box.local $ ls" {
		t.Fatal("approved command should run on the box", b, ex.ran)
	}
	// auto runs read-only without asking
	if r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": "df -h", "machine": "pc", "mode": "auto"}, nil); r.StatusCode != 200 {
		t.Fatal("auto should run df")
	}
	// root: even bypass + approved is not enough
	cmd := "rm -rf /etc/old"
	if r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": cmd, "machine": "box", "mode": "bypass", "approved": true}, nil); r.StatusCode != 403 {
		t.Fatal("root without gate must be refused")
	}
	_, b = call(t, ts, "POST", "/api/root/request", map[string]any{"command": cmd}, nil)
	var g struct{ ID string }
	json.Unmarshal([]byte(b), &g)
	call(t, ts, "POST", "/api/root/yes", map[string]any{"id": g.ID, "menu": "dialog"}, nil)
	_, b = call(t, ts, "POST", "/api/root/yes", map[string]any{"id": g.ID, "menu": "dialog"}, nil)
	if strings.Contains(b, `"granted":true`) {
		t.Fatal("same menu twice must not grant")
	}
	_, b = call(t, ts, "POST", "/api/root/yes", map[string]any{"id": g.ID, "menu": "sheet"}, nil)
	if !strings.Contains(b, `"granted":true`) {
		t.Fatal("two menus should grant", b)
	}
	if r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": cmd, "machine": "box", "mode": "ask", "approved": true, "gate": g.ID}, nil); r.StatusCode != 200 {
		t.Fatal("granted root command should run")
	}
	if r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": cmd, "machine": "box", "mode": "ask", "approved": true, "gate": g.ID}, nil); r.StatusCode != 403 {
		t.Fatal("a root grant works once")
	}
	// pentest scope
	r, b = call(t, ts, "POST", "/api/run", map[string]any{"command": "nmap -sV 10.0.0.1", "machine": "laptop", "mode": "bypass", "pentest": true, "scope": "192.168.50.0/24"}, nil)
	if r.StatusCode != 403 || !strings.Contains(b, "outside") {
		t.Fatal("out of scope must be refused", b)
	}
	if r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": "nmap -sV 192.168.50.0/24", "machine": "laptop", "mode": "bypass", "pentest": true, "scope": "192.168.50.0/24"}, nil); r.StatusCode != 200 {
		t.Fatal("in-scope scan in bypass should run")
	}
	if r, _ = call(t, ts, "POST", "/api/run", map[string]any{"command": "ls", "machine": "toaster", "mode": "bypass"}, nil); r.StatusCode != 403 {
		t.Fatal("unknown machine must be refused")
	}
}

func TestTasksAndChatSearch(t *testing.T) {
	ts, _, _ := setup(t)
	r, b := call(t, ts, "POST", "/api/tasks", map[string]any{"kind": "command", "command": "rm -rf ~/x", "machine": "box"}, nil)
	if r.StatusCode != 403 || !strings.Contains(b, "approval") {
		t.Fatal("risky queued command must be refused", b)
	}
	call(t, ts, "POST", "/api/tasks", map[string]any{"kind": "command", "command": "uptime", "machine": "box"}, nil)
	call(t, ts, "POST", "/api/tasks", map[string]any{"kind": "prompt", "prompt": "summarise"}, nil)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, b = call(t, ts, "GET", "/api/tasks", nil, nil)
		var list []tasks.Task
		json.Unmarshal([]byte(b), &list)
		done := 0
		for _, x := range list {
			if x.Status == tasks.Done {
				done++
			}
		}
		if done == 2 {
			if !strings.Contains(list[0].Output, "hello") || !strings.Contains(list[1].Output, "ran uptime") {
				t.Fatalf("outputs: %+v", list)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tasks not done: %s", b)
		}
		time.Sleep(30 * time.Millisecond)
	}
	call(t, ts, "PUT", "/api/chats", chats.Chat{ID: "c1", Title: "Swap on the box", Kind: "chat", Updated: 1,
		Messages: []chats.Message{{Role: "user", Text: "why is the box swapping so much?"}}}, nil)
	_, b = call(t, ts, "GET", "/api/chats/search?q=swapping+box", nil, nil)
	if !strings.Contains(b, `"chatId":"c1"`) || !strings.Contains(b, "swapping") {
		t.Fatal("chat search", b)
	}
	_, b = call(t, ts, "GET", "/api/memory/graph", nil, nil)
	if !strings.Contains(b, `"type":"machine"`) {
		t.Fatal("graph should have machines", b[:200])
	}
}
