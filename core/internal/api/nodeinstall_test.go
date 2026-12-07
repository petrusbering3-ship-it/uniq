package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The install must not depend on the page that started it: the request ends at
// once, the log is read later, and a second start is refused while it runs.
func TestNodeInstallRunsInTheBackground(t *testing.T) {
	ts, s, _ := setup(t)
	key := filepath.Join(t.TempDir(), "k")
	os.WriteFile(key+".pub", []byte("ssh-ed25519 AAAATEST uniq@pi\n"), 0o644)
	s.Cfg.SSHKey = key
	gate := make(chan struct{})
	s.Dialer = func(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
		<-gate
		return nil, errors.New("simulated: refused")
	}
	body := map[string]string{"node": s.Cfg.Nodes[1].Name, "host": "192.168.1.68", "user": "petrus", "password": "hunter2"}

	resp, _ := call(t, ts, "POST", "/api/setup/node", body, nil)
	if resp.StatusCode != 202 {
		t.Fatalf("start: %d", resp.StatusCode)
	} // the request is over; the install is still going
	if resp, _ = call(t, ts, "POST", "/api/setup/node", body, nil); resp.StatusCode != 409 {
		t.Errorf("second start while running: %d", resp.StatusCode)
	}
	var st struct {
		Running, Done bool
		Node, Error   string
	}
	_, out := call(t, ts, "GET", "/api/setup/node", nil, nil)
	json.Unmarshal([]byte(out), &st)
	if !st.Running || st.Done || st.Node != s.Cfg.Nodes[1].Name {
		t.Fatalf("while running: %s", out)
	}
	close(gate)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, out = call(t, ts, "GET", "/api/setup/node", nil, nil)
		st.Running, st.Done = false, false
		json.Unmarshal([]byte(out), &st)
		if st.Done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !st.Done || st.Error == "" {
		t.Fatalf("after: %s", out)
	}
	if contains(out, "hunter2") {
		t.Errorf("password leaked into the status: %s", out)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
