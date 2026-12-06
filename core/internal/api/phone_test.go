package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"uniq/internal/backup"
	"uniq/internal/phone"
)

func TestPhoneAccess(t *testing.T) {
	ts, s, _ := setup(t)
	s.UI = []byte("<!doctype html><title>Uniq</title>")
	s.Phone = phone.New(s.Cfg.DataDir)
	s.Phone.Port = 0 // any free port; the test talks to the handler directly
	s.Phone.IPs = func() []string { return []string{"192.168.1.50"} }
	s.Phone.Handler = s.PhoneHandler()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Phone.Start(ctx)
	ph := httptest.NewServer(s.PhoneHandler())
	defer ph.Close()

	get := func(path string, hdr map[string]string) (int, string) {
		req, _ := http.NewRequest("GET", ph.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r.StatusCode, string(b)
	}

	// off: the phone listener answers nothing
	if code, _ := get("/api/health", nil); code != 503 {
		t.Fatalf("off: %d", code)
	}

	// turn it on from the laptop
	r, body := call(t, ts, "POST", "/api/phone", map[string]bool{"on": true}, nil)
	var in phone.Info
	json.Unmarshal([]byte(body), &in)
	if r.StatusCode != 200 || !in.On || !strings.HasPrefix(in.URL, "http://192.168.1.50:0/?t=") {
		t.Fatalf("on: %d %s", r.StatusCode, body)
	}
	token := tokenOf(in.URL)

	// the QR code is a real PNG
	req, _ := http.NewRequest("GET", ts.URL+"/api/phone/qr.png", nil)
	req.Host = "127.0.0.1"
	req.Header.Set("X-Uniq", "1")
	qr, _ := http.DefaultClient.Do(req)
	pb, _ := io.ReadAll(qr.Body)
	if _, err := png.Decode(bytes.NewReader(pb)); err != nil || qr.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("qr: %v", err)
	}

	// page: open; API: token + header needed
	if code, b := get("/", nil); code != 200 || !strings.Contains(b, "<") {
		t.Fatalf("page: %d", code)
	}
	if code, _ := get("/api/cluster", map[string]string{"X-Uniq": "1"}); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := get("/api/cluster", map[string]string{"X-Uniq": "1", "Authorization": "Bearer nope"}); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	ok := map[string]string{"X-Uniq": "1", "Authorization": "Bearer " + token}
	if code, _ := get("/api/cluster", ok); code != 200 {
		t.Fatalf("good token: %d", code)
	}
	// another website in the phone's browser cannot use the token
	evil := map[string]string{"X-Uniq": "1", "Authorization": "Bearer " + token, "Origin": "http://evil.example"}
	if code, _ := get("/api/cluster", evil); code != 403 {
		t.Fatalf("foreign origin: %d", code)
	}
	// phone settings and the ssh key stay on the laptop
	for _, p := range []string{"/api/phone", "/api/phone/qr.png", "/api/setup"} {
		if code, _ := get(p, ok); code != 404 {
			t.Fatalf("%s from the phone: %d", p, code)
		}
	}

	// a new link logs the old phone out; off stops everything
	call(t, ts, "POST", "/api/phone", map[string]bool{"on": true, "newToken": true}, nil)
	if code, _ := get("/api/cluster", ok); code != 401 {
		t.Fatalf("old token after rotate: %d", code)
	}
	call(t, ts, "POST", "/api/phone", map[string]bool{"on": false}, nil)
	if code, _ := get("/api/health", nil); code != 503 {
		t.Fatalf("after off: %d", code)
	}
	// it remembers being on across restarts
	call(t, ts, "POST", "/api/phone", map[string]bool{"on": true}, nil)
	if !phone.New(s.Cfg.DataDir).Info().On {
		t.Fatal("phone.json not saved")
	}
}

func TestPhoneHealthSaysWhetherTheTokenWorks(t *testing.T) {
	_, s, _ := setup(t)
	s.Phone = phone.New(s.Cfg.DataDir)
	s.Phone.Port = 0
	s.Phone.IPs = func() []string { return []string{"10.0.0.2"} }
	s.Phone.Handler = s.PhoneHandler()
	in, _ := s.Phone.Set(true, false)
	defer s.Phone.Set(false, false)
	token := tokenOf(in.URL)
	ph := httptest.NewServer(s.PhoneHandler())
	defer ph.Close()
	health := func(tok string) map[string]any {
		req, _ := http.NewRequest("GET", ph.URL+"/api/health", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		r, _ := http.DefaultClient.Do(req)
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		r.Body.Close()
		return m
	}
	if m := health(""); m["authorized"] != false || m["model"] != nil {
		t.Fatalf("no token: %v", m)
	}
	if m := health(token); m["authorized"] != true {
		t.Fatalf("token: %v", m)
	}
}

func tokenOf(u string) string {
	t := strings.SplitN(u, "?t=", 2)[1]
	return strings.TrimSuffix(t, "#/")
}

func TestPhoneThroughTailscale(t *testing.T) {
	ts, s, _ := setup(t)
	s.Phone = phone.New(s.Cfg.DataDir)
	s.Phone.Port = 0
	s.Phone.IPs = func() []string { return []string{"192.168.1.50"} }
	s.Phone.Handler = s.PhoneHandler()
	defer s.Phone.Set(false, false)
	call(t, ts, "POST", "/api/phone", map[string]bool{"on": true}, nil)
	if r, _ := call(t, ts, "POST", "/api/phone", map[string]string{"remote": "http://pi.example.ts.net"}, nil); r.StatusCode != 400 {
		t.Fatal("plain http remote accepted")
	}
	_, body := call(t, ts, "POST", "/api/phone", map[string]string{"remote": "https://pi.tail1234.ts.net:8443/"}, nil)
	var in phone.Info
	json.Unmarshal([]byte(body), &in)
	if in.Remote != "https://pi.tail1234.ts.net:8443" || !strings.HasPrefix(in.URL, "https://pi.tail1234.ts.net:8443/?t=") || in.Local != "http://192.168.1.50:0/" {
		t.Fatalf("remote: %s", body)
	}
	ph := httptest.NewServer(s.PhoneHandler())
	defer ph.Close()
	req, _ := http.NewRequest("GET", ph.URL+"/api/cluster", nil)
	req.Header.Set("X-Uniq", "1")
	req.Header.Set("Authorization", "Bearer "+tokenOf(in.URL))
	req.Header.Set("Origin", "https://pi.tail1234.ts.net:8443") // the page as served through the Pi
	r, _ := http.DefaultClient.Do(req)
	if r.StatusCode != 200 {
		t.Fatalf("through the Pi: %d", r.StatusCode)
	}
}

// The Pi fetches the nightly backup with its own token, never the phone's.
func TestBackupForThePi(t *testing.T) {
	_, s, _ := setup(t)
	s.Phone = phone.New(s.Cfg.DataDir)
	s.Phone.Port = 0
	s.Phone.IPs = func() []string { return []string{"10.0.0.2"} }
	s.Phone.Handler = s.PhoneHandler()
	in, _ := s.Phone.Set(true, false)
	defer s.Phone.Set(false, false)
	phoneTok := tokenOf(in.URL)
	i := strings.Index(in.PiCmd, "-backup-token ")
	if i < 0 {
		t.Fatalf("Pi command has no backup token: %s", in.PiCmd)
	}
	backupTok := in.PiCmd[i+len("-backup-token "):]
	ph := httptest.NewServer(s.PhoneHandler())
	defer ph.Close()

	get := func(tok string) (*http.Response, []byte) {
		req, _ := http.NewRequest("GET", ph.URL+backup.Path, nil)
		if tok != "" {
			req.Header.Set(backup.Header, tok)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r, b
	}
	for _, bad := range []string{"", phoneTok, "x"} {
		if r, _ := get(bad); r.StatusCode != 401 {
			t.Fatalf("token %q: status %d", bad, r.StatusCode)
		}
	}
	if !s.Phone.Info().LastBackup.IsZero() {
		t.Fatal("no backup yet")
	}
	r, b := get(backupTok)
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("status %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range zr.File {
		found = found || f.Name == "phone.json"
	}
	if !found {
		t.Fatalf("zip has %d files, no phone.json", len(zr.File))
	}
	if s.Phone.Info().LastBackup.IsZero() {
		t.Fatal("LastBackup not set")
	}
}
