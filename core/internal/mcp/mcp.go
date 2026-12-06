// Package mcp serves the shared memory as an MCP server over stdio, so any
// agent (Claude Code in any project, Uniq's own agent) reads and writes the
// same memory. Add it to a project once and that project's agent checks memory
// before touching a machine and records what it did afterwards.
package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"uniq/internal/memory"
)

const Instructions = `Uniq shared memory: one memory shared by every project and agent on the user's machines (pc, box, laptop, mgmt).

Rules:
1. At the start of work that touches the user's machines, network or setup, call memory_context once.
2. BEFORE changing a machine (enabling Wake-on-LAN, swap, services, drivers, SSH keys, firewall, packages, boot config, ...), call memory_check with the machine and what you are about to change. If another project already did it, do not redo it; tell the user it is already done and by which project.
3. AFTER changing a machine, call memory_save with kind "change" (subject = machine, key = what, value = the new state, why = the reason).
4. Save more, not less: new facts about hardware or the network (kind "fact"), decisions and why (kind "decision"), user preferences (kind "preference"). When the user says "save this", "remember this", "gem det her" or "husk det", save it.
5. If memory_save reports a conflict, another project set a different value: ask the user before saving again with force=true.`

type Server struct {
	Mem     memory.Backend
	Project string // written into every save that does not name one
	Version string
}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

// Serve reads newline-delimited JSON-RPC from r and writes responses to w until r closes.
func (s *Server) Serve(r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			enc.Encode(rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error"}})
			continue
		}
		if len(req.ID) == 0 { // notification: never answered
			continue
		}
		res, e := s.handle(req)
		out := rpcResp{JSONRPC: "2.0", ID: req.ID}
		if e != nil {
			out.Error = e
		} else {
			out.Result = res
		}
		if err := enc.Encode(out); err != nil {
			return err
		}
	}
	return sc.Err()
}

func (s *Server) handle(req rpcReq) (any, *rpcErr) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		pv := p.ProtocolVersion
		if pv == "" {
			pv = "2025-06-18"
		}
		return map[string]any{
			"protocolVersion": pv,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "uniq-memory", "version": s.Version},
			"instructions":    Instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": tools()}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcErr{-32602, "bad params"}
		}
		text, err := s.call(p.Name, p.Arguments)
		if err != nil {
			return map[string]any{"content": []map[string]any{{"type": "text", "text": "Error: " + err.Error()}}, "isError": true}, nil
		}
		return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}, nil
	}
	return nil, &rpcErr{-32601, "method not found: " + req.Method}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func tools() []map[string]any {
	subj := str("What it is about: a machine (pc, box, laptop, mgmt) or a topic (network, cluster, user, a project name).")
	key := str("The specific thing, short and lowercase, e.g. wake-on-lan, swap, cpu, os, ssh-keys.")
	return []map[string]any{
		{
			"name":        "memory_context",
			"description": "Everything shared memory knows: preferences, decisions, machine facts, changes made by every project, open questions. Call once at the start of machine or setup work.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "memory_check",
			"description": "Before changing a machine: has any project already done or decided this? Returns the saved value and which project set it, or related memories.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"subject": subj, "key": key}, "required": []string{"subject", "key"}},
		},
		{
			"name":        "memory_save",
			"description": "Save to shared memory. Use after changing a machine (kind change), on learning a fact, after a decision, for a user preference, or when the user says save this / gem det her (kind note). Reports a conflict instead of overwriting another project's value.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"kind":    map[string]any{"type": "string", "enum": []string{"fact", "change", "decision", "preference", "note", "todo"}},
				"subject": subj, "key": str("Required for every kind except note. " + key["description"].(string)),
				"value": str("The value or state, e.g. \"enabled on enp3s0 via ethtool + systemd unit\"."),
				"why":   str("Why, in one line. Optional but helps later."),
				"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"force": map[string]any{"type": "boolean", "description": "Overwrite another project's value. Only after the user agreed."},
			}, "required": []string{"kind", "subject", "value"}},
		},
		{
			"name":        "memory_search",
			"description": "Search shared memory by words. Optional filters by subject and kind.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"query": str("Words to look for."), "subject": str("Only this subject."), "kind": str("Only this kind."),
				"limit": map[string]any{"type": "integer"},
			}, "required": []string{"query"}},
		},
		{
			"name":        "memory_forget",
			"description": "Delete one memory by id. Only when the user asks or the memory is clearly wrong.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"id": str("Memory id, e.g. m-1a2b3c4d5e6f.")}, "required": []string{"id"}},
		},
	}
}

func (s *Server) call(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Subject, Key, Kind, Value, Why, Query, ID string
		Tags                                      []string
		Force                                     bool
		Limit                                     int
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %w", err)
		}
	}
	switch name {
	case "memory_context":
		return memory.Context(s.Mem, 0)
	case "memory_check":
		r, err := s.Mem.Check(a.Subject, a.Key)
		if err != nil {
			return "", err
		}
		out := r.Message
		for _, e := range r.Similar {
			out += "\n- " + line(e)
		}
		return out, nil
	case "memory_save":
		r, err := s.Mem.Save(memory.SaveRequest{Kind: a.Kind, Subject: a.Subject, Key: a.Key, Value: a.Value, Why: a.Why,
			Project: s.Project, Tags: a.Tags, Force: a.Force})
		if err != nil {
			return "", err
		}
		return r.Message, nil
	case "memory_search":
		hits, err := s.Mem.Search(a.Query, a.Subject, a.Kind, a.Limit)
		if err != nil {
			return "", err
		}
		if len(hits) == 0 {
			return "No memories match.", nil
		}
		var lines []string
		for _, e := range hits {
			lines = append(lines, "- "+line(e))
		}
		return strings.Join(lines, "\n"), nil
	case "memory_forget":
		if err := s.Mem.Forget(a.ID); err != nil {
			return "", err
		}
		return "Forgotten " + a.ID, nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

func line(e memory.Entry) string {
	s := "[" + e.ID + "] " + e.Kind + " " + e.Subject
	if e.Key != "" {
		s += " / " + e.Key
	}
	s += ": " + e.Value
	if e.Why != "" {
		s += " (why: " + e.Why + ")"
	}
	if e.Project != "" {
		s += " [" + e.Project + ", " + e.Updated.Format("2006-01-02") + "]"
	}
	return s
}
