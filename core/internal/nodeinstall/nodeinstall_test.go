package nodeinstall

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	ok := Request{Host: "192.168.1.40", User: "petrus", Password: "pw", Command: "echo hi"}
	if err := ok.Validate(); err != nil || ok.Port != 22 || ok.Elevate != "sudo" {
		t.Fatalf("good request: %v %+v", err, ok)
	}
	for name, r := range map[string]Request{
		"no host":      {User: "u", Password: "p", Command: "c"},
		"shell in host": {Host: "a;rm -rf /", User: "u", Password: "p", Command: "c"},
		"no user":      {Host: "h", Password: "p", Command: "c"},
		"no password":  {Host: "h", User: "u", Command: "c"},
		"su no root pw": {Host: "h", User: "u", Password: "p", Elevate: "su", Command: "c"},
		"bad mode":     {Host: "h", User: "u", Password: "p", Elevate: "doas", Command: "c"},
		"no command":   {Host: "h", User: "u", Password: "p"},
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWrap(t *testing.T) {
	cmd, in := wrap(Request{Elevate: "sudo", Password: "pw", Command: "setup"})
	if !strings.HasPrefix(cmd, "sudo -S") || !strings.HasPrefix(in, "pw\n") || !strings.Contains(in, "setup") {
		t.Errorf("sudo: %q %q", cmd, in)
	}
	cmd, in = wrap(Request{Elevate: "su", RootPassword: "rp", Password: "pw", Command: "setup"})
	if !strings.HasPrefix(cmd, "su ") || !strings.HasPrefix(in, "rp\n") || strings.Contains(in, "pw\n") {
		t.Errorf("su: %q %q", cmd, in)
	}
	cmd, in = wrap(Request{Elevate: "none", Password: "pw", Command: "setup"})
	if cmd != "bash -s" || strings.Contains(in, "pw") {
		t.Errorf("none: %q %q", cmd, in)
	}
}

func TestPasswordsNeverReachTheOutput(t *testing.T) {
	r := Request{Password: "hunter2", RootPassword: "toor99"}
	got := clean("Password: hunter2 and toor99\r", r)
	if strings.Contains(got, "hunter2") || strings.Contains(got, "toor99") {
		t.Errorf("leaked: %q", got)
	}
}
