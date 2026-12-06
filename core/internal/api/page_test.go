package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"uniq/internal/webui"
)

func TestPageAndSetup(t *testing.T) {
	ts, s, _ := setup(t)
	s.UI = []byte("<!doctype html><title>Uniq</title>")
	s.Files = webui.Files

	// the page needs no X-Uniq header (a browser address bar cannot send one)
	r, body := call(t, ts, "GET", "/", nil, map[string]string{"X-Uniq": ""})
	if r.StatusCode != 200 || !strings.Contains(body, "<title>Uniq</title>") || r.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("page: %d %q", r.StatusCode, body)
	}
	// but it is still only served on localhost without a token (DNS rebinding)
	req, _ := http.NewRequest("GET", ts.URL+"/", nil)
	req.Host = "evil.example"
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 403 {
		t.Fatalf("page on a foreign Host must be refused: %v %v", err, r.StatusCode)
	}
	// home-screen app files
	if r, b := call(t, ts, "GET", "/manifest.webmanifest", nil, map[string]string{"X-Uniq": ""}); r.StatusCode != 200 || !strings.Contains(b, `"display": "standalone"`) {
		t.Fatalf("manifest: %d", r.StatusCode)
	}
	if r, _ := call(t, ts, "GET", "/assets/icons/icon-180.png", nil, map[string]string{"X-Uniq": ""}); r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("icon: %d", r.StatusCode)
	}
	if r, _ := call(t, ts, "GET", "/assets/icons/../../webui.go", nil, map[string]string{"X-Uniq": ""}); r.StatusCode == 200 {
		t.Fatal("path escape")
	}
	if r, _ := call(t, ts, "GET", "/nope", nil, nil); r.StatusCode != 404 {
		t.Fatalf("unknown path: %d", r.StatusCode)
	}
	// the API still needs the header
	if r, _ := call(t, ts, "GET", "/api/setup", nil, map[string]string{"X-Uniq": ""}); r.StatusCode != 403 {
		t.Fatalf("api without header: %d", r.StatusCode)
	}

	key := t.TempDir() + "/uniq_ed25519"
	os.WriteFile(key+".pub", []byte("ssh-ed25519 AAAATEST uniq@mgmt\n"), 0o644)
	s.Cfg.SSHKey = key
	r, body = call(t, ts, "GET", "/api/setup", nil, nil)
	var info struct {
		PublicKey string
		Nodes     []struct{ Name, Command string }
	}
	json.Unmarshal([]byte(body), &info)
	if r.StatusCode != 200 || info.PublicKey != "ssh-ed25519 AAAATEST uniq@mgmt" || len(info.Nodes) != 3 {
		t.Fatalf("setup: %d %s", r.StatusCode, body)
	}
	if !strings.Contains(info.Nodes[0].Command, `--mgmt-key "ssh-ed25519 AAAATEST uniq@mgmt"`) {
		t.Fatalf("node command: %s", info.Nodes[0].Command)
	}
}
