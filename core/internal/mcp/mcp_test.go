package mcp

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"uniq/internal/memory"
)

func run(t *testing.T, s *Server, msgs ...string) []map[string]any {
	var out bytes.Buffer
	if err := s.Serve(strings.NewReader(strings.Join(msgs, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var res []map[string]any
	dec := json.NewDecoder(&out)
	for dec.More() {
		var m map[string]any
		dec.Decode(&m)
		res = append(res, m)
	}
	return res
}

func text(m map[string]any) string {
	r := m["result"].(map[string]any)
	return r["content"].([]any)[0].(map[string]any)["text"].(string)
}

// Two projects share one memory: the second sees that the first enabled WoL.
func TestTwoProjectsShareMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.json")
	m1, _ := memory.NewFileStore(path)
	m2, _ := memory.NewFileStore(path)
	a := &Server{Mem: m1, Project: "fable-stuff", Version: "test"}
	b := &Server{Mem: m2, Project: "homelab", Version: "test"}

	res := run(t, a,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_save","arguments":{"kind":"change","subject":"pc","key":"wol","value":"enabled on enp3s0","why":"wake the PC from mgmt"}}}`,
	)
	if len(res) != 3 {
		t.Fatalf("notification must not be answered; got %d responses", len(res))
	}
	if res[0]["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatal("protocol version not echoed")
	}
	if n := len(res[1]["result"].(map[string]any)["tools"].([]any)); n != 5 {
		t.Fatalf("want 5 tools, got %d", n)
	}
	if !strings.Contains(text(res[2]), "Saved") {
		t.Fatal(text(res[2]))
	}

	res = run(t, b,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_check","arguments":{"subject":"PC","key":"Wake on LAN"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"memory_save","arguments":{"kind":"change","subject":"pc","key":"wake-on-lan","value":"disabled"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"nope"}`,
	)
	if got := text(res[0]); !strings.Contains(got, "fable-stuff") || !strings.Contains(got, "enabled") {
		t.Fatalf("project b should see a's change: %s", got)
	}
	if got := text(res[1]); !strings.Contains(got, "Conflict") {
		t.Fatalf("expected conflict: %s", got)
	}
	if res[2]["error"] == nil {
		t.Fatal("unknown method should error")
	}
}
