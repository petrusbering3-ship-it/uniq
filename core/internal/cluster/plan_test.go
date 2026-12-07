package cluster

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"uniq/internal/config"
	"uniq/internal/runner"
	"uniq/internal/stats"
)

func gb(total float64, gpuGB float64) *stats.Node {
	n := &stats.Node{MemTotalMB: int(total * 1024), MemAvailMB: int(total * 1024)}
	if gpuGB > 0 {
		n.GPUs = []stats.GPU{{Name: "RTX 2060", MemTotalMB: int(gpuGB * 1024)}}
	}
	return n
}

func TestPlanFillsTheGPUFirst(t *testing.T) {
	cfg := config.Default()
	mem := map[string]*stats.Node{"pc": gb(16, 6), "box": gb(8, 0), "laptop": gb(8, 0)}
	p := MakePlan(cfg, cfg.Big, mem)
	if !p.Known || !p.Fits {
		t.Fatalf("%+v", p)
	}
	// need 19.3: gpu 5.4, then 13.9 over RAM 14.5 (pc) / 5.5 (box, head) / 6.5 (laptop)
	if got := p.RPCList(); got != "pc.local:50052,pc.local:50053,127.0.0.1:50052,laptop.local:50052" {
		t.Fatalf("rpc order: %s", got)
	}
	if p.Slots[0].Kind != "gpu" || p.Slots[0].ShareGB != 5.4 {
		t.Fatalf("gpu share: %+v", p.Slots[0])
	}
	sum := 0.0
	for _, s := range p.Slots {
		sum += s.ShareGB
		if s.ShareGB > s.UsableGB {
			t.Fatalf("slot over capacity: %+v", s)
		}
	}
	if sum < 19.2 || sum > 19.4 {
		t.Fatalf("shares add to %.2f, want 19.3 (%s)", sum, p.Split())
	}
	if !strings.HasPrefix(p.Note, "fits") {
		t.Fatal(p.Note)
	}
}

func TestPlanTooSmall(t *testing.T) {
	cfg := config.Default()
	// tiny box and laptop: 14.5 + 5.4 + 1.5 + 2.5 = 23.9 fits; shrink the pc instead
	p := MakePlan(cfg, cfg.Big, map[string]*stats.Node{"pc": gb(8, 6), "box": gb(4, 0), "laptop": gb(4, 0)})
	if p.Fits || !p.SwapOnly {
		t.Fatalf("needs swap: %+v", p)
	}
	p = MakePlan(cfg, cfg.Big, map[string]*stats.Node{"pc": gb(4, 2), "box": gb(4, 0), "laptop": gb(4, 0)})
	if p.Fits || p.SwapOnly || !strings.HasPrefix(p.Note, "does not fit") {
		t.Fatalf("must not fit: %+v", p)
	}
	// unknown memory never holds the model back
	p = MakePlan(cfg, cfg.Big, map[string]*stats.Node{"box": gb(8, 0)})
	if !p.Fits || p.Known {
		t.Fatalf("unknown: %+v", p)
	}
}

// statsExec answers the stats command with fixed sizes per node.
type statsExec struct {
	fakeExec
	sizes map[string]string // ssh target -> stats output
}

func (s *statsExec) Run(ctx context.Context, target, command string, on func(runner.Line)) (int, error) {
	if command == stats.Command {
		for _, l := range strings.Split(s.sizes[target], "\n") {
			on(runner.Line{Stream: "out", Text: l})
		}
		return 0, nil
	}
	return s.fakeExec.Run(ctx, target, command, on)
}

func memOut(gbRAM int, gpuMB int) string {
	o := "#mem\nMemTotal: " + itoa(gbRAM*1024*1024) + " kB\nMemAvailable: " + itoa(gbRAM*1024*1024) + " kB\n#gpu\n"
	if gpuMB > 0 {
		o += "RTX 2060, 300, " + itoa(gpuMB) + ", 0, 40\n"
	}
	return o
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestSwitchPassesTheSplitAndStaysSmallWhenItCannotFit(t *testing.T) {
	c, _, up := setup(t)
	ex := &statsExec{sizes: map[string]string{
		"uniq@pc.local": memOut(16, 6144), "uniq@box.local": memOut(8, 0), "uniq@laptop.local": memOut(8, 0),
	}}
	c.ex = ex
	var got []map[string]*stats.Node
	c.OnStats = func(m map[string]*stats.Node) { got = append(got, m) }
	up["box"], up["laptop"], up["pc"] = true, true, true
	for i := 0; i < 3; i++ {
		c.Tick(context.Background())
	}
	sw := ex.switches()
	last := sw[len(sw)-1]
	if !strings.Contains(last, "uniq-switch big --rpc pc.local:50052,pc.local:50053,127.0.0.1:50052,laptop.local:50052 --split 5.4,") {
		t.Fatalf("switch: %v", sw)
	}
	s := c.Status()
	if s.Plan == nil || !s.Plan.Fits || s.Nodes[0].Stats == nil || s.Nodes[0].Stats.GPUs[0].MemTotalMB != 6144 {
		t.Fatalf("status: %+v", s)
	}
	if len(got) != 3 || got[0]["pc"] == nil {
		t.Fatalf("OnStats: %d", len(got))
	}

	// a cluster too small for the big model stays on the small one
	c2, _, up2 := setup(t)
	ex2 := &statsExec{sizes: map[string]string{
		"uniq@pc.local": memOut(4, 2048), "uniq@box.local": memOut(4, 0), "uniq@laptop.local": memOut(4, 0),
	}}
	c2.ex = ex2
	up2["box"], up2["laptop"], up2["pc"] = true, true, true
	for i := 0; i < 4; i++ {
		c2.Tick(context.Background())
	}
	if s := c2.Status(); s.Profile != "small" || !strings.Contains(s.Waiting, "does not fit") {
		t.Fatalf("should stay small: %+v", s)
	}
}

func TestOptionalNodeJoinsOnlyWhenUp(t *testing.T) {
	cfg := config.Default()
	// no laptop: the big model fits on the pc and the box alone (5.4 GPU + 14.5 + 5.5 RAM >= 19.3)
	p := MakePlan(cfg, cfg.Big, map[string]*stats.Node{"pc": gb(16, 6), "box": gb(8, 0)})
	if !p.Known || !p.Fits || strings.Contains(p.RPCList(), "laptop") {
		t.Fatalf("without the laptop: %+v rpc=%s", p, p.RPCList())
	}
	// the laptop reports in: it joins the split
	p = MakePlan(cfg, cfg.Big, map[string]*stats.Node{"pc": gb(16, 6), "box": gb(8, 0), "laptop": gb(8, 0)})
	if !strings.Contains(p.RPCList(), "laptop.local:50052") {
		t.Fatalf("laptop up but not used: %s", p.RPCList())
	}
	// a required node with unknown memory still makes the plan a guess
	p = MakePlan(cfg, cfg.Big, map[string]*stats.Node{"box": gb(8, 0)})
	if p.Known {
		t.Fatal("pc missing: plan cannot be known")
	}
}

func TestRequiredAndHead(t *testing.T) {
	cfg := config.Default()
	if got := strings.Join(cfg.Required(cfg.Big.Needs), ","); got != "pc,box" {
		t.Fatalf("required: %s", got)
	}
	cfg.Optional = []string{"box"} // the head is never optional: llama-server runs there
	if !strings.Contains(strings.Join(cfg.Required(cfg.Small.Needs), ","), "box") {
		t.Fatal("head must stay required")
	}
}
