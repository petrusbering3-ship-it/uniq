// Package memory is the shared memory every agent and project reads and writes.
//
// One JSON file holds everything Uniq knows about your machines, decisions and
// preferences. Several processes can use it at once (uniq-core plus one MCP
// server per project), so every operation takes a lock file, re-reads the file,
// changes it and writes it back atomically.
//
// The point: before an agent changes a machine it calls Check. If another
// project already did it ("wake-on-lan on pc: enabled, by project fable-stuff"),
// the agent skips it instead of redoing or undoing the work.
package memory

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kinds of entry.
const (
	Fact       = "fact"       // something true about a machine or the setup ("pc cpu: i5-10400F")
	Change     = "change"     // something an agent did to a machine ("wake-on-lan on pc: enabled")
	Decision   = "decision"   // a choice and why ("backend language: Go")
	Preference = "preference" // how you like things ("guides: no step-by-step guides")
	Note       = "note"       // free text, e.g. from "save this" in a chat
	Todo       = "todo"       // something still missing ("box specs: unknown")
)

// Kinds that are keyed (one current value per subject+key) and can conflict.
var keyed = map[string]bool{Fact: true, Change: true, Decision: true, Preference: true, Todo: true}

// ValidKind reports whether k is a known kind.
func ValidKind(k string) bool { return keyed[k] || k == Note }

type Revision struct {
	Value   string    `json:"value"`
	Project string    `json:"project,omitempty"`
	Why     string    `json:"why,omitempty"`
	At      time.Time `json:"at"`
}

type Entry struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	Subject string     `json:"subject"`
	Key     string     `json:"key,omitempty"`
	Value   string     `json:"value"`
	Why     string     `json:"why,omitempty"`
	Project string     `json:"project,omitempty"`
	Tags    []string   `json:"tags,omitempty"`
	Created time.Time  `json:"created"`
	Updated time.Time  `json:"updated"`
	History []Revision `json:"history,omitempty"`
}

type SaveRequest struct {
	Kind    string   `json:"kind"`
	Subject string   `json:"subject"`
	Key     string   `json:"key,omitempty"`
	Value   string   `json:"value"`
	Why     string   `json:"why,omitempty"`
	Project string   `json:"project,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	// Force overwrites a value another project set. Without it that is a conflict.
	Force bool `json:"force,omitempty"`
}

// Save statuses.
const (
	Created   = "created"
	Updated   = "updated"
	Unchanged = "unchanged"
	Conflict  = "conflict"
)

type SaveResult struct {
	Status  string `json:"status"`
	Entry   *Entry `json:"entry,omitempty"`
	Message string `json:"message"`
}

type CheckResult struct {
	Found   bool    `json:"found"`
	Entry   *Entry  `json:"entry,omitempty"`
	Similar []Entry `json:"similar,omitempty"`
	Message string  `json:"message"`
}

// Backend is implemented by the local file store and by the HTTP client that
// talks to a uniq-core somewhere else on the network.
type Backend interface {
	Check(subject, key string) (CheckResult, error)
	Save(req SaveRequest) (SaveResult, error)
	Search(query, subject, kind string, limit int) ([]Entry, error)
	Forget(id string) error
	All() ([]Entry, error)
}

// ---------------------------------------------------------------- names

// Different agents name the same thing differently. Canonical keys stop
// "wol" and "wake-on-lan" from becoming two separate memories.
var aliases = map[string]string{
	"wol": "wake-on-lan", "wakeonlan": "wake-on-lan", "wake-on-lan": "wake-on-lan", "wake_on_lan": "wake-on-lan",
	"memory": "ram", "ram-size": "ram", "processor": "cpu", "graphics": "gpu", "graphics-card": "gpu", "video-card": "gpu",
	"operating-system": "os", "distro": "os", "swapfile": "swap", "swap-file": "swap",
	"thinkpad": "box", "thinkpad-box": "box", "ai-laptop": "laptop", "management-laptop": "mgmt",
	"control-laptop": "mgmt", "desktop": "pc", "gaming-pc": "pc", "main-pc": "pc",
	"ssh-key": "ssh-keys", "ssh": "ssh", "hostname": "hostname", "ip": "ip-address", "ip-addr": "ip-address",
}

// Canon lowercases, turns spaces and underscores into dashes and applies aliases.
func Canon(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer(" ", "-", "_", "-", "/", "-").Replace(s)
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-")
	if a, ok := aliases[s]; ok {
		return a
	}
	return s
}

// ---------------------------------------------------------------- file store

type FileStore struct {
	Path string
	mu   sync.Mutex // in-process; the lock file covers other processes
	Now  func() time.Time
}

func NewFileStore(path string) (*FileStore, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return &FileStore{Path: path, Now: time.Now}, nil
}

type fileData struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

func (s *FileStore) lock() (func(), error) {
	s.mu.Lock()
	lp := s.Path + ".lock"
	deadline := time.Now().Add(8 * time.Second)
	for {
		f, err := os.OpenFile(lp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%d", os.Getpid())
			f.Close()
			return func() { os.Remove(lp); s.mu.Unlock() }, nil
		}
		// A lock older than 15s belongs to a process that died mid-write.
		if st, e := os.Stat(lp); e == nil && time.Since(st.ModTime()) > 15*time.Second {
			os.Remove(lp)
			continue
		}
		if time.Now().After(deadline) {
			s.mu.Unlock()
			return nil, errors.New("memory is locked by another process (" + lp + ")")
		}
		time.Sleep(8 * time.Millisecond)
	}
}

func (s *FileStore) read() (*fileData, error) {
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return &fileData{Version: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	var d fileData
	if len(strings.TrimSpace(string(b))) == 0 {
		return &fileData{Version: 1}, nil
	}
	if err := json.Unmarshal(b, &d); err != nil {
		// Keep the broken file for inspection rather than silently losing it.
		bad := s.Path + ".corrupt-" + time.Now().Format("20060102-150405")
		os.Rename(s.Path, bad)
		return nil, fmt.Errorf("memory file was unreadable, moved it to %s: %w", bad, err)
	}
	return &d, nil
}

func (s *FileStore) write(d *fileData) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

func (s *FileStore) view(fn func(d *fileData)) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	fn(d)
	return nil
}

func (s *FileStore) update(fn func(d *fileData) error) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(d); err != nil {
		return err
	}
	return s.write(d)
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "m-" + hex.EncodeToString(b)
}

func findKeyed(d *fileData, subject, key string) int {
	for i, e := range d.Entries {
		if e.Key != "" && e.Subject == subject && e.Key == key && keyed[e.Kind] {
			return i
		}
	}
	return -1
}

func (s *FileStore) Check(subject, key string) (CheckResult, error) {
	subject, key = Canon(subject), Canon(key)
	var res CheckResult
	err := s.view(func(d *fileData) {
		if i := findKeyed(d, subject, key); i >= 0 {
			e := d.Entries[i]
			res = CheckResult{Found: true, Entry: &e, Message: describe(e)}
			return
		}
		// related = same thing on this machine, else the same thing anywhere
		res.Similar = search(d.Entries, key, subject, "", 5)
		if len(res.Similar) == 0 {
			res.Similar = search(d.Entries, key, "", "", 5)
		}
		if len(res.Similar) > 0 {
			res.Message = fmt.Sprintf("Nothing saved under %s / %s exactly, but there are %d related memories. Read them before acting.", subject, key, len(res.Similar))
		} else {
			res.Message = fmt.Sprintf("Nothing saved about %s / %s. Nobody has recorded doing this.", subject, key)
		}
	})
	return res, err
}

func describe(e Entry) string {
	by := ""
	if e.Project != "" {
		by = " (by project " + e.Project + ")"
	}
	return fmt.Sprintf("%s / %s = %s%s, last updated %s", e.Subject, e.Key, e.Value, by, e.Updated.Format("2006-01-02"))
}

func (s *FileStore) Save(req SaveRequest) (SaveResult, error) {
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	if req.Kind == "" {
		req.Kind = Fact
	}
	if !ValidKind(req.Kind) {
		return SaveResult{}, fmt.Errorf("unknown kind %q (use fact, change, decision, preference, note or todo)", req.Kind)
	}
	req.Subject = Canon(req.Subject)
	req.Key = Canon(req.Key)
	req.Value = strings.TrimSpace(req.Value)
	if req.Subject == "" {
		req.Subject = "general"
	}
	if req.Value == "" {
		return SaveResult{}, errors.New("value is empty")
	}
	if keyed[req.Kind] && req.Key == "" {
		return SaveResult{}, fmt.Errorf("a %s needs a key (what it is about, e.g. \"wake-on-lan\")", req.Kind)
	}
	now := s.Now()
	var res SaveResult
	err := s.update(func(d *fileData) error {
		if keyed[req.Kind] {
			if i := findKeyed(d, req.Subject, req.Key); i >= 0 {
				e := &d.Entries[i]
				if strings.EqualFold(e.Value, req.Value) {
					e.Updated = now
					if req.Why != "" && e.Why == "" {
						e.Why = req.Why
					}
					e.Tags = mergeTags(e.Tags, req.Tags)
					cp := *e
					res = SaveResult{Status: Unchanged, Entry: &cp, Message: "Already known: " + describe(cp)}
					return nil
				}
				if e.Project != "" && req.Project != "" && e.Project != req.Project && !req.Force {
					cp := *e
					res = SaveResult{Status: Conflict, Entry: &cp, Message: fmt.Sprintf(
						"Conflict: project %s set %s / %s to %q. Not overwritten. Ask the user, then save again with force=true if they agree.",
						e.Project, e.Subject, e.Key, e.Value)}
					return nil
				}
				e.History = append(e.History, Revision{Value: e.Value, Project: e.Project, Why: e.Why, At: e.Updated})
				if len(e.History) > 20 {
					e.History = e.History[len(e.History)-20:]
				}
				e.Value, e.Why, e.Updated = req.Value, req.Why, now
				if req.Project != "" {
					e.Project = req.Project
				}
				if req.Kind != e.Kind {
					e.Kind = req.Kind
				}
				e.Tags = mergeTags(e.Tags, req.Tags)
				cp := *e
				res = SaveResult{Status: Updated, Entry: &cp, Message: "Updated: " + describe(cp)}
				return nil
			}
		}
		e := Entry{ID: newID(), Kind: req.Kind, Subject: req.Subject, Key: req.Key, Value: req.Value, Why: req.Why,
			Project: req.Project, Tags: mergeTags(nil, req.Tags), Created: now, Updated: now}
		d.Entries = append(d.Entries, e)
		res = SaveResult{Status: Created, Entry: &e, Message: "Saved: " + describe(e)}
		return nil
	})
	return res, err
}

func mergeTags(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range append(append([]string{}, a...), b...) {
		t = Canon(t)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func (s *FileStore) Search(query, subject, kind string, limit int) ([]Entry, error) {
	var out []Entry
	err := s.view(func(d *fileData) { out = search(d.Entries, query, Canon(subject), kind, limit) })
	return out, err
}

func (s *FileStore) Forget(id string) error {
	return s.update(func(d *fileData) error {
		for i, e := range d.Entries {
			if e.ID == id {
				d.Entries = append(d.Entries[:i], d.Entries[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("no memory with id %s", id)
	})
}

func (s *FileStore) All() ([]Entry, error) {
	var out []Entry
	err := s.view(func(d *fileData) { out = append(out, d.Entries...) })
	sort.Slice(out, func(i, j int) bool {
		if out[i].Subject != out[j].Subject {
			return out[i].Subject < out[j].Subject
		}
		return out[i].Key < out[j].Key
	})
	return out, err
}

// ---------------------------------------------------------------- search

func words(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r > 127)
	})
	var out []string
	for _, w := range f {
		w = strings.Trim(w, "-.")
		if len(w) < 2 || stop[w] {
			continue
		}
		out = append(out, w)
		if a := Canon(w); a != w {
			out = append(out, a)
		}
		// "wake-on-lan" should also match "wake" and "lan"
		if strings.Contains(w, "-") {
			for _, p := range strings.Split(w, "-") {
				if len(p) > 2 && !stop[p] {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

var stop = map[string]bool{"the": true, "a": true, "an": true, "is": true, "of": true, "on": true, "to": true,
	"and": true, "or": true, "in": true, "for": true, "it": true, "my": true, "what": true, "how": true,
	"do": true, "does": true, "this": true, "that": true, "with": true, "be": true, "we": true, "i": true,
	"det": true, "er": true, "og": true, "på": true, "at": true, "den": true, "en": true, "et": true, "jeg": true}

// partMatch: w equals one dash-part of a key, or starts one (for words of 4+ letters).
// "lan" matches "wake-on-lan" but not "language".
func partMatch(key, w string) bool {
	if strings.Contains(w, "-") {
		return strings.Contains(key, w)
	}
	for _, p := range strings.Split(key, "-") {
		if p == w || len(w) >= 4 && strings.HasPrefix(p, w) {
			return true
		}
	}
	return false
}

// wordIn: w appears in text as a whole word (or as a word prefix for 4+ letters).
func wordIn(text, w string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], w)
		if j < 0 {
			return false
		}
		j += i
		before := j == 0 || !isWordByte(text[j-1])
		end := j + len(w)
		after := end == len(text) || !isWordByte(text[end])
		if before && (after || len(w) >= 4) {
			return true
		}
		i = j + 1
	}
}

func isWordByte(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b >= 0x80 }

func search(entries []Entry, query, subject, kind string, limit int) []Entry {
	q := words(query)
	type scored struct {
		e Entry
		s int
	}
	var hits []scored
	for _, e := range entries {
		if subject != "" && e.Subject != subject {
			continue
		}
		if kind != "" && e.Kind != kind {
			continue
		}
		score := 0
		if len(q) == 0 {
			score = 1 // empty query lists everything (filtered)
		}
		for _, w := range q {
			switch {
			case e.Subject == w:
				score += 4
			case partMatch(e.Subject, w):
				score += 2
			}
			if e.Key == w {
				score += 4
			} else if partMatch(e.Key, w) {
				score += 2
			}
			if wordIn(strings.ToLower(e.Value+" "+e.Why), w) {
				score++
			}
			for _, t := range e.Tags {
				if t == w {
					score += 2
				}
			}
		}
		if score > 0 {
			hits = append(hits, scored{e, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].s != hits[j].s {
			return hits[i].s > hits[j].s
		}
		return hits[i].e.Updated.After(hits[j].e.Updated)
	})
	if limit <= 0 {
		limit = 20
	}
	var out []Entry
	for i := 0; i < len(hits) && i < limit; i++ {
		out = append(out, hits[i].e)
	}
	return out
}

// ---------------------------------------------------------------- context

// Context renders the memories an agent should know at the start of a session:
// every preference, decision and todo, plus facts and changes, grouped by subject.
func Context(b Backend, limit int) (string, error) {
	all, err := b.All()
	if err != nil {
		return "", err
	}
	if len(all) == 0 {
		return "Shared memory is empty.", nil
	}
	order := []string{Preference, Decision, Fact, Change, Todo, Note}
	title := map[string]string{Preference: "Preferences", Decision: "Decisions", Fact: "Facts", Change: "Changes made to machines", Todo: "Still unknown / to do", Note: "Notes"}
	var sb strings.Builder
	n := 0
	for _, k := range order {
		var lines []string
		for _, e := range all {
			if e.Kind != k {
				continue
			}
			if limit > 0 && n >= limit {
				break
			}
			n++
			line := "- " + e.Subject
			if e.Key != "" {
				line += " / " + e.Key
			}
			line += ": " + e.Value
			if e.Why != "" {
				line += " (why: " + e.Why + ")"
			}
			if e.Project != "" && (k == Change || k == Decision) {
				line += " [" + e.Project + ", " + e.Updated.Format("2006-01-02") + "]"
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			sb.WriteString("## " + title[k] + "\n" + strings.Join(lines, "\n") + "\n\n")
		}
	}
	return strings.TrimSpace(sb.String()), nil
}

// ---------------------------------------------------------------- graph

type GraphNode struct {
	ID      string            `json:"id"`
	Label   string            `json:"label"`
	Type    string            `json:"type"`
	Desc    string            `json:"desc"`
	Details map[string]string `json:"details,omitempty"`
}
type GraphLink struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

var machineNames = map[string]bool{"pc": true, "box": true, "laptop": true, "mgmt": true}

// Graph turns memories into nodes and links for the app's 3D graph:
// you -> subjects (machines, topics) -> entries, and entries -> the project that made them.
func Graph(entries []Entry) ([]GraphNode, []GraphLink) {
	nodes := []GraphNode{{ID: "you", Label: "you", Type: "you", Desc: "Everything Uniq remembers, across all projects."}}
	var links []GraphLink
	seen := map[string]bool{"you": true}
	add := func(n GraphNode) {
		if !seen[n.ID] {
			seen[n.ID] = true
			nodes = append(nodes, n)
		}
	}
	for _, e := range entries {
		sid := "s:" + e.Subject
		t := "topic"
		if machineNames[e.Subject] {
			t = "machine"
		}
		if !seen[sid] {
			add(GraphNode{ID: sid, Label: e.Subject, Type: t, Desc: strings.Title(t) + " in shared memory"})
			links = append(links, GraphLink{"you", sid})
		}
		label := e.Key
		if label == "" {
			label = e.Value
			if len(label) > 28 {
				label = strings.ToValidUTF8(label[:28], "") + "…"
			}
		}
		nt := "fact"
		if e.Kind == Preference {
			nt = "preference"
		}
		det := map[string]string{"kind": e.Kind, "subject": e.Subject, "updated": e.Updated.Format("2006-01-02 15:04")}
		if e.Key != "" {
			det["key"] = e.Key
		}
		if e.Project != "" {
			det["project"] = e.Project
		}
		if e.Why != "" {
			det["why"] = e.Why
		}
		if len(e.History) > 0 {
			det["previous"] = e.History[len(e.History)-1].Value
		}
		add(GraphNode{ID: e.ID, Label: label, Type: nt, Desc: e.Value, Details: det})
		links = append(links, GraphLink{sid, e.ID})
		if e.Project != "" {
			pid := "p:" + e.Project
			if !seen[pid] {
				add(GraphNode{ID: pid, Label: e.Project, Type: "project", Desc: "Project that wrote to memory"})
			}
			links = append(links, GraphLink{e.ID, pid})
		}
	}
	return nodes, links
}
