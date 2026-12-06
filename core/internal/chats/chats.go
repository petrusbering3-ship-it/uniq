// Package chats keeps a copy of every chat on disk so old chats can be searched
// from any device and survive a browser reset. The app syncs each chat after it changes.
package chats

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type Message struct {
	Role    string `json:"role"`
	Text    string `json:"text"`
	Created int64  `json:"created,omitempty"`
}

type Chat struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Kind     string    `json:"kind"`
	Scope    string    `json:"scope,omitempty"`
	Updated  int64     `json:"updated"`
	Messages []Message `json:"messages"`
}

type Hit struct {
	ChatID  string `json:"chatId"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Snippet string `json:"snippet"`
	Score   int    `json:"score"`
	Updated int64  `json:"updated"`
}

type Store struct {
	path string
	mu   sync.Mutex
	m    map[string]Chat
}

func Open(path string) (*Store, error) {
	s := &Store{path: path, m: map[string]Chat{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err == nil && len(b) > 0 {
		var list []Chat
		if json.Unmarshal(b, &list) == nil {
			for _, c := range list {
				s.m[c.ID] = c
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Store) flush() error {
	list := make([]Chat, 0, len(s.m))
	for _, c := range s.m {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Updated > list[j].Updated })
	b, _ := json.Marshal(list)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Put(c Chat) error {
	if c.ID == "" {
		return errors.New("chat needs an id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[c.ID] = c
	return s.flush()
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return s.flush()
}

func (s *Store) List() []Chat {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Chat, 0, len(s.m))
	for _, c := range s.m {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	return out
}

// Search scores every message by how many query words it contains and returns
// the best chats with a snippet around the first match.
func (s *Store) Search(q string, limit int) []Hit {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var hits []Hit
	for _, c := range s.m {
		best, snip := 0, ""
		title := strings.ToLower(c.Title)
		tscore := 0
		for _, w := range words {
			if strings.Contains(title, w) {
				tscore += 2
			}
		}
		for _, m := range c.Messages {
			lt := strings.ToLower(m.Text)
			sc := 0
			first := -1
			for _, w := range words {
				if i := strings.Index(lt, w); i >= 0 {
					sc++
					if first < 0 || i < first {
						first = i
					}
				}
			}
			if sc > best {
				best, snip = sc, snippet(m.Text, first)
			}
		}
		if best+tscore > 0 {
			if snip == "" && len(c.Messages) > 0 {
				snip = snippet(c.Messages[0].Text, 0)
			}
			hits = append(hits, Hit{ChatID: c.ID, Title: c.Title, Kind: c.Kind, Snippet: snip, Score: best + tscore, Updated: c.Updated})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Updated > hits[j].Updated
	})
	if limit <= 0 {
		limit = 20
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func snippet(t string, at int) string {
	r := []rune(t)
	// convert byte offset to rune offset approximately
	start := len([]rune(t[:max(0, min(at, len(t)))])) - 40
	if start < 0 {
		start = 0
	}
	end := start + 140
	if end > len(r) {
		end = len(r)
	}
	s := strings.Join(strings.Fields(string(r[start:end])), " ")
	if start > 0 {
		s = "…" + s
	}
	if end < len(r) {
		s += "…"
	}
	return s
}
