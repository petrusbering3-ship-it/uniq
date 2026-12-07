package cluster

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"uniq/internal/config"
	"uniq/internal/llm"
	"uniq/internal/runner"
)

// fakeExec records commands instead of running them.
type fakeExec struct {
	mu   sync.Mutex
	ran  []string
	prof string
}

func (f *fakeExec) Run(ctx context.Context, target, command string, on func(runner.Line)) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, target+": "+command)
	if strings.HasPrefix(command, "cat /var/lib/uniq/active-profile") {
		if f.prof == "" {
			return 1, nil
		}
		on(runner.Line{Stream: "out", Text: f.prof})
		return 0, nil
	}
	if strings.HasPrefix(command, "cat /etc/uniq/node.json") {
		on(runner.Line{Stream: "out", Text: `{"cpu":"Intel i5-8250U","ramGB":16}`})
		return 0, nil
	}
	return 0, nil
}

func (f *fakeExec) switches() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s []string
	for _, r := range f.ran {
		if strings.Contains(r, "uniq-switch") {
			s = append(s, r)
		}
	}
	return s
}

func setup(t *testing.T) (*Controller, *fakeExec, map[string]bool) {
	llama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(llama.Close)
	cfg := config.Default()
	cfg.LlamaURL = llama.URL
	up := map[string]bool{}
	var mu sync.Mutex
	ex := &fakeExec{}
	c := New(cfg, llm.New(cfg.LlamaBase()), ex)
	c.Dial = func(ctx context.Context, addr string) bool {
		mu.Lock()
		defer mu.Unlock()
		host := strings.Split(addr, ":")[0]
		for _, n := range cfg.Nodes {
			if n.Host == host {
				return up[n.Name]
			}
		}
		return false
	}
	return c, ex, up
}

func TestAutoSwitchFollowsThePC(t *testing.T) {
	c, ex, up := setup(t)
	ctx := context.Background()
	infos := map[string]bool{}
	c.OnNodeInfo = func(n string, info map[string]any) { infos[n] = true }

	// PC in Windows: small model on box + laptop.
	up["box"], up["laptop"] = true, true
	c.Tick(ctx)
	if s := c.Status(); s.Profile != "small" || !s.PCInWin {
		t.Fatalf("want small with pc in windows, got %+v", s)
	}
	// PC boots Debian: stays small until it has been up for UpChecks (3) checks.
	up["pc"] = true
	c.Tick(ctx)
	c.Tick(ctx)
	if c.Status().Profile != "small" {
		t.Fatal("switched up too early")
	}
	c.Tick(ctx)
	if c.Status().Profile != "big" {
		t.Fatal("should be big after 3 healthy checks")
	}
	// One missed check does not drop the big model; two do.
	up["pc"] = false
	c.Tick(ctx)
	if c.Status().Profile != "big" {
		t.Fatal("one blip should not switch down")
	}
	c.Tick(ctx)
	if c.Status().Profile != "small" {
		t.Fatal("pc gone twice: should be small")
	}
	if got := ex.switches(); len(got) != 3 || !strings.Contains(got[0], "uniq@box.local: sudo /usr/local/bin/uniq-switch small") {
		t.Fatalf("switch commands: %v", got)
	}
	if !infos["box"] || !infos["pc"] {
		t.Fatalf("node info should be collected: %v", infos)
	}
}

func TestNeverSwitchMidAnswer(t *testing.T) {
	c, _, up := setup(t)
	ctx := context.Background()
	up["box"], up["laptop"], up["pc"] = true, true, true
	for i := 0; i < 3; i++ {
		c.Tick(ctx)
	}
	done := c.Busy()
	up["pc"] = false
	c.Tick(ctx)
	c.Tick(ctx)
	if s := c.Status(); s.Profile != "big" || s.Waiting == "" {
		t.Fatalf("must wait for the answer: %+v", s)
	}
	done()
	c.Tick(ctx)
	if c.Status().Profile != "small" {
		t.Fatal("should switch once idle")
	}
}

func TestReadsActiveProfileAndManual(t *testing.T) {
	c, ex, up := setup(t)
	ex.prof = "big"
	up["box"], up["laptop"], up["pc"] = true, true, true
	c.Tick(context.Background())
	if c.Status().Profile != "big" || len(ex.switches()) != 0 {
		t.Fatal("already running big: no restart needed")
	}
	c.SetManual("small")
	c.Tick(context.Background())
	if c.Status().Profile != "small" {
		t.Fatal("manual override ignored")
	}
	if c.SetManual("huge") == nil {
		t.Fatal("unknown profile accepted")
	}
}

func TestMagicPacket(t *testing.T) {
	p, err := MagicPacket("aa:bb:cc:dd:ee:ff")
	if err != nil || len(p) != 102 || p[6] != 0xaa || p[101] != 0xff {
		t.Fatal(err, len(p))
	}
	if _, err := MagicPacket("nope"); err == nil {
		t.Fatal("bad mac accepted")
	}
}

type failExec struct{ fakeExec }

func (f *failExec) Run(ctx context.Context, target, command string, on func(runner.Line)) (int, error) {
	f.fakeExec.Run(ctx, target, command, on)
	if strings.Contains(command, "uniq-switch") {
		return 1, nil
	}
	return 1, nil
}

func TestFailedSwitchBacksOff(t *testing.T) {
	c, _, up := setup(t)
	fe := &failExec{}
	c.ex = fe
	now := time.Now()
	c.Now = func() time.Time { return now }
	up["box"], up["laptop"] = true, true
	c.Tick(context.Background())
	c.Tick(context.Background())
	c.Tick(context.Background())
	if n := len(fe.switches()); n != 1 {
		t.Fatalf("should not retry right away, tried %d times", n)
	}
	if s := c.Status(); s.LastError == "" || !strings.Contains(s.Waiting, "retrying") {
		t.Fatalf("%+v", s)
	}
	now = now.Add(31 * time.Second)
	c.Tick(context.Background())
	if n := len(fe.switches()); n != 2 {
		t.Fatalf("should retry after the back-off, tried %d", n)
	}
}

// The cluster must run before the AI laptop exists: the laptop is optional.
func TestRunsWithoutTheLaptop(t *testing.T) {
	c, ex, up := setup(t)
	ctx := context.Background()
	up["box"] = true // laptop never comes up
	c.Tick(ctx)
	if s := c.Status(); s.Profile != "small" || !s.PCInWin {
		t.Fatalf("box alone should run small: %+v", s)
	}
	up["pc"] = true
	c.Tick(ctx)
	c.Tick(ctx)
	c.Tick(ctx)
	if c.Status().Profile != "big" {
		t.Fatalf("pc + box should run big without the laptop: %+v", c.Status())
	}
	sw := ex.switches()
	for _, s := range sw {
		if strings.Contains(s, "laptop") {
			t.Fatalf("switch used the laptop: %s", s)
		}
	}
	// The box alone runs the model itself (no loopback worker, which is slow and doubles
	// the RAM). With no stats yet there is no split, but the list must still leave the laptop out.
	if !strings.Contains(sw[0], "uniq-switch small --rpc none") ||
		!strings.Contains(sw[len(sw)-1], "uniq-switch big --rpc pc.local:50052,pc.local:50053,127.0.0.1:50052") {
		t.Fatalf("workers: %v", sw)
	}
}
