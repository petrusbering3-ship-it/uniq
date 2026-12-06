package runner

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestSSHUsesTheKey(t *testing.T) {
	a := strings.Join(Shell{Key: "/home/u/.ssh/uniq_ed25519"}.argv("uniq@10.0.0.2", "uptime"), " ")
	if !strings.Contains(a, "-i /home/u/.ssh/uniq_ed25519 -o IdentitiesOnly=yes uniq@10.0.0.2 -- uptime") {
		t.Fatal(a)
	}
	if a := strings.Join(Shell{}.argv("uniq@10.0.0.2", "uptime"), " "); strings.Contains(a, " -i ") {
		t.Fatal(a)
	}
}

func TestLocalRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	out, code, err := Capture(context.Background(), Shell{}, "local", "echo hi; exit 3")
	if err != nil || code != 3 || out != "hi\n" {
		t.Fatalf("%q %d %v", out, code, err)
	}
}
