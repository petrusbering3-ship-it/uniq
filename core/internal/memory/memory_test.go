package memory

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func store(t *testing.T) *FileStore {
	s, err := NewFileStore(filepath.Join(t.TempDir(), "memory.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAliasesMakeOneMemory(t *testing.T) {
	s := store(t)
	r, err := s.Save(SaveRequest{Kind: Change, Subject: "PC", Key: "WoL", Value: "enabled on enp3s0", Project: "fable-stuff"})
	if err != nil || r.Status != Created {
		t.Fatal(r, err)
	}
	c, _ := s.Check("pc", "Wake on LAN")
	if !c.Found || c.Entry.Project != "fable-stuff" {
		t.Fatalf("other project should see it: %+v", c)
	}
}

func TestConflictBetweenProjects(t *testing.T) {
	s := store(t)
	s.Save(SaveRequest{Kind: Change, Subject: "pc", Key: "swap", Value: "3 GB", Project: "uniq"})
	r, _ := s.Save(SaveRequest{Kind: Change, Subject: "pc", Key: "swap", Value: "16 GB", Project: "other"})
	if r.Status != Conflict {
		t.Fatalf("want conflict, got %s", r.Status)
	}
	c, _ := s.Check("pc", "swap")
	if c.Entry.Value != "3 GB" {
		t.Fatal("conflict must not overwrite")
	}
	r, _ = s.Save(SaveRequest{Kind: Change, Subject: "pc", Key: "swap", Value: "16 GB", Project: "other", Force: true})
	if r.Status != Updated || len(r.Entry.History) != 1 || r.Entry.History[0].Value != "3 GB" {
		t.Fatalf("force should update and keep history: %+v", r)
	}
	// same value again: unchanged
	r, _ = s.Save(SaveRequest{Kind: Change, Subject: "pc", Key: "swap", Value: "16 gb", Project: "third"})
	if r.Status != Unchanged {
		t.Fatalf("same value should be unchanged, got %s", r.Status)
	}
}

func TestSameProjectUpdates(t *testing.T) {
	s := store(t)
	s.Save(SaveRequest{Kind: Fact, Subject: "box", Key: "ram", Value: "8 GB", Project: "uniq"})
	r, _ := s.Save(SaveRequest{Kind: Fact, Subject: "box", Key: "ram", Value: "16 GB", Project: "uniq"})
	if r.Status != Updated {
		t.Fatal(r.Status)
	}
}

func TestNotesNeedNoKeyAndSearch(t *testing.T) {
	s := store(t)
	s.Save(SaveRequest{Kind: Note, Subject: "chat", Value: "the router admin page is on 192.168.1.1"})
	s.Save(SaveRequest{Kind: Fact, Subject: "pc", Key: "gpu", Value: "RTX 2060 6GB"})
	hits, _ := s.Search("router admin", "", "", 5)
	if len(hits) != 1 || !strings.Contains(hits[0].Value, "router") {
		t.Fatalf("%+v", hits)
	}
	hits, _ = s.Search("what graphics card", "", "", 5)
	if len(hits) == 0 || hits[0].Key != "gpu" {
		t.Fatalf("alias search failed: %+v", hits)
	}
	if _, err := s.Save(SaveRequest{Kind: Fact, Subject: "pc", Value: "x"}); err == nil {
		t.Fatal("fact without key should fail")
	}
}

func TestCheckSuggestsSimilar(t *testing.T) {
	s := store(t)
	s.Save(SaveRequest{Kind: Change, Subject: "pc", Key: "wake-on-lan", Value: "enabled"})
	c, _ := s.Check("pc", "wake")
	if c.Found || len(c.Similar) == 0 {
		t.Fatalf("expected similar hit: %+v", c)
	}
}

// Several processes (one MCP server per project) write at once.
func TestConcurrentWritersLoseNothing(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// separate store objects = separate "processes" sharing the lock file
			s, _ := NewFileStore(filepath.Join(dir, "memory.json"))
			for i := 0; i < 15; i++ {
				if _, err := s.Save(SaveRequest{Kind: Note, Subject: "load", Value: fmt.Sprintf("w%d-%d", w, i)}); err != nil {
					t.Error(err)
				}
			}
		}(w)
	}
	wg.Wait()
	s, _ := NewFileStore(filepath.Join(dir, "memory.json"))
	all, _ := s.All()
	if len(all) != 60 {
		t.Fatalf("lost writes: %d of 60", len(all))
	}
}

func TestSeedIsIdempotentAndContext(t *testing.T) {
	s := store(t)
	n, err := ApplySeed(s, "uniq")
	if err != nil || n != len(Seed) {
		t.Fatal(n, err)
	}
	n, _ = ApplySeed(s, "uniq")
	if n != 0 {
		t.Fatal("second seed should create nothing")
	}
	ctx, _ := Context(s, 0)
	for _, want := range []string{"## Preferences", "i5-10400F", "## Still unknown"} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("context missing %q", want)
		}
	}
	all, _ := s.All()
	nodes, links := Graph(all)
	if len(nodes) < len(all) || len(links) < len(all) {
		t.Fatal("graph too small")
	}
}
