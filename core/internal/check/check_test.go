package check

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"uniq/internal/config"
	"uniq/internal/runner"
)

type fakeExec map[string]int // target -> exit code for every command

func (f fakeExec) Run(ctx context.Context, target, cmd string, on func(runner.Line)) (int, error) {
	code, ok := f[target]
	if !ok {
		return 255, errors.New("Permission denied (publickey)")
	}
	if strings.HasPrefix(cmd, "echo ") {
		on(runner.Line{Text: strings.TrimPrefix(cmd, "echo ")})
	}
	return code, nil
}

func TestRun(t *testing.T) {
	cfg := &config.Config{Head: "box", Nodes: []config.Node{
		{Name: "pc", Host: "pc.local", SSH: "uniq@pc.local", RPCPorts: []int{50052, 50053}, DualBoot: true},
		{Name: "box", Host: "box.local", SSH: "uniq@box.local", RPCPorts: []int{50052}},
		{Name: "laptop", Host: "laptop.local", SSH: "uniq@laptop.local", RPCPorts: []int{50052}},
	}}
	d := Deps{
		Lookup: func(_ context.Context, h string) error {
			if h == "pc.local" {
				return errors.New("no such host")
			}
			return nil
		},
		Dial: func(_ context.Context, addr string) bool { return addr != "laptop.local:50052" },
		Exec: fakeExec{"uniq@box.local": 0},
		LLM:  func(context.Context) (bool, string) { return false, "loading model" },
		MCP:  func() (bool, string) { return true, "" },
	}
	res := Run(context.Background(), cfg, d)
	got := map[string]Result{}
	var order []string
	for _, r := range res {
		got[r.Machine+"/"+r.What] = r
		if len(order) == 0 || order[len(order)-1] != r.Machine {
			order = append(order, r.Machine)
		}
	}
	if strings.Join(order, ",") != "pc,box,laptop,this laptop" {
		t.Fatalf("order %v", order)
	}
	pc := got["pc/found as pc.local"]
	if pc.OK || !strings.Contains(pc.Fix, "Windows") {
		t.Fatalf("pc: %+v", pc)
	}
	if _, ok := got["pc/SSH login as uniq@pc.local"]; ok {
		t.Fatal("pc not found: should stop there")
	}
	if !got["box/SSH login as uniq@box.local"].OK || !got["box/may switch models"].OK {
		t.Fatalf("box: %+v", res)
	}
	if m := got["box/model server"]; m.OK || m.Detail != "loading model" {
		t.Fatalf("model: %+v", m)
	}
	if l := got["laptop/SSH login as uniq@laptop.local"]; l.OK || !strings.Contains(l.Detail, "publickey") {
		t.Fatalf("laptop ssh: %+v", l)
	}
	if got["laptop/model worker (port 50052)"].OK {
		t.Fatal("laptop port should be down")
	}
	if k := got["this laptop/SSH key"]; k.OK {
		t.Fatalf("no key configured: %+v", k)
	}
}

func TestOKHasNoFix(t *testing.T) {
	cfg := &config.Config{Nodes: []config.Node{{Name: "box", Host: "box.local", RPCPorts: []int{1}}}}
	d := Deps{Lookup: func(context.Context, string) error { return nil }, Dial: func(context.Context, string) bool { return true }}
	for _, r := range Run(context.Background(), cfg, d) {
		if r.OK && (r.Detail != "" || r.Fix != "") {
			t.Fatalf("%+v", r)
		}
	}
}

func TestSpeedAndDelay(t *testing.T) {
	cfg := &config.Config{Nodes: []config.Node{{Name: "box", Host: "box.local", RPCPorts: []int{1}}}}
	n := 0
	d := Deps{
		Lookup: func(context.Context, string) error { return nil },
		Dial:   func(context.Context, string) bool { return true },
		Ping: func(context.Context, string) (time.Duration, bool) {
			n++
			return time.Duration(n) * 2 * time.Millisecond, true // 2,4,6,8,10 ms: middle 6
		},
		SpeedTest: func(context.Context) (string, float64, string, error) { return "Gemma", 20, "", nil },
		Speeds:    []Speed{{Name: "Gemma", TPS: 20, Measured: time.Now()}, {Name: "Qwen 27B"}},
	}
	got := map[string]Result{}
	for _, r := range Run(context.Background(), cfg, d) {
		got[r.What] = r
		if r.Info && !r.OK {
			t.Fatalf("info rows never count as problems: %+v", r)
		}
	}
	if r := got["network delay"]; !strings.HasPrefix(r.Detail, "6.0 ms: looks like Wi-Fi") {
		t.Fatalf("delay: %+v", r)
	}
	if r := got["Gemma, right now"]; r.Detail != "15 words/s (20.0 tokens/s)" {
		t.Fatalf("speed: %+v", r)
	}
	if r := got["Qwen 27B"]; !strings.Contains(r.Detail, "not used yet") {
		t.Fatalf("unused: %+v", r)
	}
}

func TestBackupRow(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if r := backupRow("laptop", time.Time{}, now); r.OK || r.Fix == "" {
		t.Fatalf("never: %+v", r)
	}
	if r := backupRow("laptop", now.Add(-3*24*time.Hour), now); r.OK {
		t.Fatalf("stale: %+v", r)
	}
	if r := backupRow("laptop", now.Add(-10*time.Hour), now); !r.OK || r.Fix != "" {
		t.Fatalf("fresh: %+v", r)
	}
}

func TestPiChecksNameThePiAndItsOwnBackup(t *testing.T) {
	cfg := config.Default()
	cfg.Role, cfg.BackupDir, cfg.SSHKey = "pi", "/var/lib/uniq-core/backups", ""
	var rows []Result
	for _, r := range laptop(context.Background(), cfg, Deps{LastBackup: time.Now().Add(-time.Hour)}) {
		rows = append(rows, r)
	}
	if len(rows) != 2 || rows[0].Machine != "this Pi" || !strings.Contains(rows[0].Fix, "pi install") {
		t.Fatalf("rows %+v", rows)
	}
	if !rows[1].OK || !strings.Contains(rows[1].What, "nightly backup of Uniq's data") {
		t.Errorf("backup row %+v", rows[1])
	}
	// no backup yet: red, and the fix names the Pi's own log, not the laptop's phone port
	rows = laptop(context.Background(), cfg, Deps{})
	if rows[1].OK || !strings.Contains(rows[1].Fix, "journalctl -u uniq-core") {
		t.Errorf("never-backed-up row %+v", rows[1])
	}
}
