package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestZipFetchPruneRestore(t *testing.T) {
	data := t.TempDir()
	os.WriteFile(filepath.Join(data, "memory.json"), []byte(`{"entries":[1]}`), 0o644)
	os.WriteFile(filepath.Join(data, "chats.json"), []byte(`[]`), 0o644)
	os.WriteFile(filepath.Join(data, "uniq.log"), []byte("not backed up"), 0o644)
	os.WriteFile(filepath.Join(data, "memory.json.tmp"), []byte("half written"), 0o644)

	laptop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get(Header) != "tok" {
			http.Error(w, "no", 401)
			return
		}
		Zip(data, w)
	}))
	defer laptop.Close()
	u, _ := url.Parse(laptop.URL)

	dir := t.TempDir()
	if _, err := Fetch(context.Background(), laptop.Client(), u, "wrong", dir, time.Now()); err == nil {
		t.Fatal("wrong token accepted")
	}
	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	var last string
	for i := 0; i < Keep+3; i++ {
		name, err := Fetch(context.Background(), laptop.Client(), u, "tok", dir, start.Add(time.Duration(i)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		last = name
	}
	if got := list(dir); len(got) != Keep || got[len(got)-1] != last {
		t.Fatalf("kept %d, newest %v", len(got), got)
	}

	zr, _ := zip.OpenReader(last)
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	zr.Close()
	if len(names) != 2 {
		t.Fatalf("zip holds %v (only the .json files)", names)
	}

	// restore into a fresh folder, and over an existing file
	to := t.TempDir()
	os.WriteFile(filepath.Join(to, "memory.json"), []byte("old"), 0o644)
	done, err := Restore(last, to)
	if err != nil || len(done) != 2 {
		t.Fatalf("restore %v %v", done, err)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "memory.json")); string(b) != `{"entries":[1]}` {
		t.Fatalf("restored %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "memory.json.before-restore")); string(b) != "old" {
		t.Fatal("the replaced file was not kept")
	}
}

func TestRestoreIgnoresPaths(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, _ := zw.Create("../evil.json")
	f.Write([]byte("x"))
	zw.Close()
	p := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(p, buf.Bytes(), 0o644)
	if _, err := Restore(p, t.TempDir()); err == nil {
		t.Fatal("a zip with only a path outside the folder should restore nothing")
	}
}

func TestLocalBackupKeepsTheLast14(t *testing.T) {
	data, dir := t.TempDir(), filepath.Join(t.TempDir(), "backups")
	os.WriteFile(filepath.Join(data, "memory.json"), []byte(`{"a":1}`), 0o600)
	base := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	var last string
	for i := 0; i < Keep+3; i++ {
		name, err := WriteLocal(data, dir, base.Add(time.Duration(i)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		last = name
	}
	if n := len(list(dir)); n != Keep {
		t.Fatalf("%d backups kept, want %d", n, Keep)
	}
	restored := t.TempDir()
	if got, err := Restore(last, restored); err != nil || len(got) != 1 {
		t.Fatalf("restore: %v %v", got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(restored, "memory.json")); string(b) != `{"a":1}` {
		t.Errorf("restored %q", b)
	}
}
