package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func fakeGitHub(t *testing.T, bin []byte, sum string) *httptest.Server {
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + Repo + "/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"build-42","body":"notes","assets":[
				{"name":"uniq.exe","browser_download_url":"%[1]s/dl/uniq.exe"},
				{"name":"checksums.txt","browser_download_url":"%[1]s/dl/checksums.txt"}]}`, ts.URL)
		case "/dl/uniq.exe":
			w.Write(bin)
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  uniq.exe\nabc  other\n", sum)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestDownloadChecksTheSum(t *testing.T) {
	bin := []byte("new uniq")
	h := sha256.Sum256(bin)
	ts := fakeGitHub(t, bin, hex.EncodeToString(h[:]))
	c := New("uniq.exe")
	c.API, c.From = ts.URL, ts.URL+"/dl/"
	rel, err := c.Latest(context.Background())
	if err != nil || rel.Build != 42 {
		t.Fatalf("%v %+v", err, rel)
	}
	p, err := c.Download(context.Background(), rel, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new uniq" {
		t.Fatal("wrong content")
	}

	// tampered file
	ts2 := fakeGitHub(t, []byte("evil"), hex.EncodeToString(h[:]))
	c.API, c.From = ts2.URL, ts2.URL+"/dl/"
	rel, _ = c.Latest(context.Background())
	if _, err := c.Download(context.Background(), rel, t.TempDir()); err == nil {
		t.Fatal("a file that does not match its checksum must be refused")
	}

	// downloads from anywhere else are refused
	c.From = "https://github.com/" + Repo + "/releases/download/"
	if _, err := c.Latest(context.Background()); err == nil {
		t.Fatal("foreign download address accepted")
	}
}

func TestBuild(t *testing.T) {
	for in, want := range map[string]int{"build-7": 7, "12": 12, "dev": 0, "": 0, "build-x": 0} {
		if Build(in) != want {
			t.Errorf("%q", in)
		}
	}
}
