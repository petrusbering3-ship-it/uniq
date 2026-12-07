// Package cluster watches the nodes and keeps the right model loaded.
//
// Every few seconds it checks each node's rpc-server ports. The big model needs
// the pc; the pc is dual boot, so "unreachable" normally means "booted into
// Windows for games". Then the controller loads the small model on the box +
// laptop. When the pc has been back in Debian for a few checks in a row, it
// switches up again. It never switches in the middle of an answer.
package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"uniq/internal/config"
	"uniq/internal/llm"
	"uniq/internal/runner"
	"uniq/internal/stats"
)

type NodeStatus struct {
	Name       string       `json:"name"`
	Host       string       `json:"host"`
	State      string       `json:"state"` // up, partial, down, windows
	Ports      map[int]bool `json:"ports"`
	LastSeen   time.Time    `json:"lastSeen,omitempty"`
	UpStreak   int          `json:"upStreak"`
	DownStreak int          `json:"downStreak"`
	CanWake    bool         `json:"canWake"`
	// Stats: memory, GPU, load and temperature right now (nil = not reachable over ssh).
	Stats *stats.Node `json:"stats,omitempty"`
}

type Status struct {
	Nodes      []NodeStatus `json:"nodes"`
	Profile    string       `json:"profile"`    // loaded now: big, small or ""
	Model      string       `json:"model"`      // its display name
	Desired    string       `json:"desired"`    // what the controller wants loaded
	Manual     string       `json:"manual"`     // forced profile, "" = automatic
	AutoSwitch bool         `json:"autoSwitch"` //
	Switching  bool         `json:"switching"`
	Waiting    string       `json:"waiting,omitempty"` // why a wanted switch has not happened yet
	LlamaOK    bool         `json:"llamaOk"`
	LlamaMsg   string       `json:"llamaMsg"`
	PCInWin    bool         `json:"pcInWindows"`
	LastSwitch time.Time    `json:"lastSwitch,omitempty"`
	LastError  string       `json:"lastError,omitempty"`
	Checked    time.Time    `json:"checked"`
	// Plan: how the wanted (or loaded) model is split over the nodes, and whether it fits.
	Plan *Plan `json:"plan,omitempty"`
	// Models: every model you can pick, with its measured speed.
	Models []Choice `json:"models"`
}

type Controller struct {
	cfg  *config.Config
	llm  *llm.Client
	ex   runner.Executor
	Dial func(ctx context.Context, addr string) bool
	Now  func() time.Time
	// OnChange is called after every check whose result differs from the last.
	OnChange func(Status)
	// OnNodeUp is called the first time a node comes up, with /etc/uniq/node.json from it.
	OnNodeInfo func(node string, info map[string]any)
	// OnStats is called after every check with fresh node stats (for the live view).
	OnStats func(map[string]*stats.Node)

	busy atomic.Int32
	// tick: one check at a time (the timer, the tray and the API all start
	// them), so streaks count real checks and known is never raced
	tick      sync.Mutex
	mu        sync.Mutex
	st        Status
	streaks   map[string]*NodeStatus
	infoGot   map[string]bool
	mem       map[string]*stats.Node // last stats seen per node, kept while it is away
	known     bool                   // active profile read from the head yet
	lastSig   string
	speeds    map[string]speed
	speedFile string
	// after a failed switch, wait before trying the same profile again
	failedProfile string
	retryAt       time.Time
}

func New(cfg *config.Config, l *llm.Client, ex runner.Executor) *Controller {
	c := &Controller{cfg: cfg, llm: l, ex: ex, Now: time.Now, streaks: map[string]*NodeStatus{}, infoGot: map[string]bool{}, mem: map[string]*stats.Node{}}
	c.Dial = func(ctx context.Context, addr string) bool {
		d := net.Dialer{Timeout: 1500 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}
	c.st.AutoSwitch = cfg.AutoSwitch
	for _, n := range cfg.Nodes {
		c.streaks[n.Name] = &NodeStatus{Name: n.Name, Host: n.Host, State: "down", Ports: map[int]bool{}, CanWake: n.MAC != ""}
	}
	return c
}

// Busy marks an answer in progress; the returned func ends it.
func (c *Controller) Busy() func() {
	c.busy.Add(1)
	var once sync.Once
	return func() { once.Do(func() { c.busy.Add(-1) }) }
}

// Active reports whether an answer is streaming right now.
func (c *Controller) Active() bool { return c.busy.Load() > 0 }

func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.st
	s.Nodes = append([]NodeStatus(nil), c.st.Nodes...)
	s.Models = c.choicesLocked()
	return s
}

func (c *Controller) SetManual(profile string) error {
	if profile != "" && c.cfg.Model(profile) == nil {
		return fmt.Errorf("unknown profile %q", profile)
	}
	c.mu.Lock()
	c.st.Manual = profile
	c.mu.Unlock()
	return nil
}

func (c *Controller) SetAuto(on bool) {
	c.mu.Lock()
	c.st.AutoSwitch = on
	c.mu.Unlock()
}

// Run checks until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	c.Tick(ctx)
	t := time.NewTicker(c.cfg.CheckEvery.Duration)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Tick(ctx)
		}
	}
}

// Tick does one check-decide-switch round.
func (c *Controller) Tick(ctx context.Context) {
	c.tick.Lock()
	defer c.tick.Unlock()
	now := c.Now()
	var wg sync.WaitGroup
	type res struct {
		name  string
		ports map[int]bool
	}
	results := make(chan res, len(c.cfg.Nodes))
	for _, n := range c.cfg.Nodes {
		wg.Add(1)
		go func(n config.Node) {
			defer wg.Done()
			p := map[int]bool{}
			for _, port := range n.RPCPorts {
				p[port] = c.Dial(ctx, net.JoinHostPort(n.Host, fmt.Sprint(port)))
			}
			results <- res{n.Name, p}
		}(n)
	}
	wg.Wait()
	close(results)
	newlyUp := []string{}
	c.mu.Lock()
	for r := range results {
		ns := c.streaks[r.name]
		node := c.cfg.Node(r.name)
		ns.Ports = r.ports
		up, all := 0, len(r.ports)
		for _, ok := range r.ports {
			if ok {
				up++
			}
		}
		switch {
		case all > 0 && up == all:
			ns.State = "up"
		case up > 0:
			ns.State = "partial"
		case node.DualBoot:
			ns.State = "windows"
		default:
			ns.State = "down"
		}
		if ns.State == "up" {
			ns.UpStreak++
			ns.DownStreak = 0
			ns.LastSeen = now
			if !c.infoGot[r.name] {
				c.infoGot[r.name] = true
				newlyUp = append(newlyUp, r.name)
			}
		} else {
			ns.DownStreak++
			ns.UpStreak = 0
		}
	}
	reach := []config.Node{}
	for _, n := range c.cfg.Nodes {
		if st := c.streaks[n.Name].State; (st == "up" || st == "partial") && n.SSH != "" {
			reach = append(reach, n)
		}
	}
	c.mu.Unlock()
	fresh := c.collectStats(ctx, reach)
	c.mu.Lock()
	for name, st := range fresh {
		c.mem[name] = st
	}

	c.st.Nodes = c.st.Nodes[:0]
	pcWin := false
	for _, n := range c.cfg.Nodes {
		ns := *c.streaks[n.Name]
		ports := map[int]bool{}
		for k, v := range ns.Ports {
			ports[k] = v
		}
		ns.Ports = ports
		ns.Stats = fresh[n.Name]
		c.st.Nodes = append(c.st.Nodes, ns)
		if ns.State == "windows" {
			pcWin = true
		}
	}
	c.st.PCInWin = pcWin
	c.st.Checked = now
	c.mu.Unlock()

	if !c.known {
		c.readActiveProfile(ctx)
	}
	ok, msg := c.llm.Health(ctx)
	c.mu.Lock()
	c.st.LlamaOK, c.st.LlamaMsg = ok, msg
	desired, why := c.decide()
	c.st.Desired = desired
	c.st.Waiting = why
	c.st.Plan = nil
	if p := c.planFor(desired); p != nil {
		c.st.Plan = p
	} else if p := c.planFor(c.st.Profile); p != nil {
		c.st.Plan = p
	}
	shouldSwitch := desired != "" && desired != c.st.Profile && !c.st.Switching
	if shouldSwitch && desired == c.failedProfile && now.Before(c.retryAt) {
		c.st.Waiting = "last switch failed, retrying at " + c.retryAt.Format("15:04:05")
		shouldSwitch = false
	}
	if shouldSwitch && c.busy.Load() > 0 {
		c.st.Waiting = "waiting for the current answer to finish"
		shouldSwitch = false
	}
	if desired == "" && c.st.Profile == "" {
		c.st.Waiting = "not enough nodes up for any model"
	}
	if shouldSwitch {
		c.st.Switching = true
	}
	c.mu.Unlock()

	if shouldSwitch {
		err := c.load(ctx, desired)
		c.mu.Lock()
		c.st.Switching = false
		if err != nil {
			c.st.LastError = err.Error()
			c.failedProfile, c.retryAt = desired, c.Now().Add(30*time.Second)
		} else {
			c.st.Profile, c.st.LastError, c.st.LastSwitch = desired, "", c.Now()
			c.failedProfile = ""
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	c.st.Model = c.modelName(c.st.Profile)
	st := c.st
	st.Nodes = append([]NodeStatus(nil), c.st.Nodes...)
	st.Models = c.choicesLocked()
	sig := signature(st)
	changed := sig != c.lastSig
	c.lastSig = sig
	c.mu.Unlock()
	if changed && c.OnChange != nil {
		c.OnChange(st)
	}
	if len(fresh) > 0 && c.OnStats != nil {
		c.OnStats(fresh)
	}
	for _, n := range newlyUp {
		c.fetchNodeInfo(ctx, n)
	}
}

func signature(s Status) string {
	var b strings.Builder
	for _, n := range s.Nodes {
		b.WriteString(n.Name + n.State + ",")
	}
	fmt.Fprintf(&b, "%s|%s|%s|%v|%v|%s|%s|%v", s.Profile, s.Desired, s.Manual, s.Switching, s.LlamaOK, s.LastError, s.Waiting, s.AutoSwitch)
	return b.String()
}

func (c *Controller) modelName(p string) string {
	if m := c.cfg.Model(p); m != nil {
		return m.Name
	}
	return ""
}

// decide picks the profile to run, and says why when it holds back.
// Must be called with c.mu held.
func (c *Controller) decide() (string, string) {
	if c.st.Manual != "" {
		return c.st.Manual, ""
	}
	if !c.st.AutoSwitch {
		return c.st.Profile, ""
	}
	allUp := func(names []string, streak int) bool {
		for _, n := range names {
			ns := c.streaks[n]
			if ns == nil || ns.State != "up" || ns.UpStreak < streak {
				return false
			}
		}
		return len(names) > 0
	}
	anyGone := func(names []string) bool {
		for _, n := range names {
			if ns := c.streaks[n]; ns == nil || ns.DownStreak >= 2 {
				return true
			}
		}
		return false
	}
	big, small := c.cfg.Big, c.cfg.Small
	why := ""
	if p := MakePlan(c.cfg, big, c.mem); !p.Fits && !p.SwapOnly {
		// the nodes are there but their memory is not enough: stay small
		why = "big model " + p.Note
	} else {
		if allUp(c.cfg.Required(big.Needs), c.cfg.UpChecks) {
			return big.Profile, ""
		}
		// Hysteresis: one missed check does not drop the big model.
		if c.st.Profile == big.Profile && !anyGone(c.cfg.Required(big.Needs)) {
			return big.Profile, ""
		}
	}
	if allUp(c.cfg.Required(small.Needs), 1) {
		return small.Profile, why
	}
	return "", why
}

// planFor returns the split for a profile ("" or unknown = nil). Needs c.mu.
func (c *Controller) planFor(profile string) *Plan {
	if m := c.cfg.Model(profile); m != nil {
		p := MakePlan(c.cfg, *m, c.mem)
		return &p
	}
	return nil
}

// switchArgs is the layer split handed to uniq-switch, once every node's
// memory is known. Empty = let llama-server split evenly.
func (c *Controller) switchArgs(profile string) string {
	c.mu.Lock()
	p := c.planFor(profile)
	c.mu.Unlock()
	if p == nil || len(p.Slots) == 0 || p.NeedGB <= 0 {
		return ""
	}
	if c.onlyHead(p) {
		return "--rpc none"
	}
	if !p.Known {
		// Memory is not known yet, so no layer split. But an optional node that is not
		// up must still stay out: the box's default worker list would dial it and fail.
		return c.withoutAbsentOptional(profile, p)
	}
	return "--rpc " + p.RPCList() + " --split " + p.Split()
}

// onlyHead: every slot of the plan is on the head node, so the head runs the model
// itself. Going through its own RPC worker over loopback only costs speed and RAM.
func (c *Controller) onlyHead(p *Plan) bool {
	if len(p.Slots) == 0 {
		return false
	}
	for _, s := range p.Slots {
		if s.Node != c.cfg.Head {
			return false
		}
	}
	return true
}

// withoutAbsentOptional is "--rpc <every worker of the nodes in use>" when an optional
// node of the model is not in the plan, else "" (the node's own default list is right).
func (c *Controller) withoutAbsentOptional(profile string, p *Plan) string {
	m := c.cfg.Model(profile)
	if m == nil {
		return ""
	}
	inPlan := map[string]bool{}
	for _, s := range p.Slots {
		inPlan[s.Node] = true
	}
	var eps []string
	skipped := false
	for _, name := range m.Needs {
		n := c.cfg.Node(name)
		if n == nil {
			continue
		}
		if c.cfg.IsOptional(name) && !inPlan[name] {
			skipped = true
			continue
		}
		host := n.Host
		if name == c.cfg.Head {
			host = "127.0.0.1"
		}
		for _, port := range n.RPCPorts {
			eps = append(eps, ep(host, port))
		}
	}
	if !skipped || len(eps) == 0 {
		return ""
	}
	return "--rpc " + strings.Join(eps, ",")
}

// collectStats asks each reachable node for its memory, GPU and load, in parallel.
func (c *Controller) collectStats(ctx context.Context, nodes []config.Node) map[string]*stats.Node {
	out := map[string]*stats.Node{}
	if c.ex == nil || len(nodes) == 0 {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Add(1)
		go func(n config.Node) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			txt, code, err := runner.Capture(cctx, c.ex, n.SSH, stats.Command)
			if err != nil || code != 0 {
				return
			}
			st := stats.Parse(txt)
			if st.MemTotalMB == 0 {
				return
			}
			st.At = c.Now()
			mu.Lock()
			out[n.Name] = &st
			mu.Unlock()
		}(n)
	}
	wg.Wait()
	return out
}

func (c *Controller) headTarget() string {
	if h := c.cfg.Node(c.cfg.Head); h != nil && h.SSH != "" {
		return h.SSH
	}
	return "local"
}

func (c *Controller) load(ctx context.Context, profile string) error {
	if c.ex == nil {
		return errors.New("no executor")
	}
	cmd := strings.ReplaceAll(c.cfg.SwitchCommand, "{profile}", profile)
	args := c.switchArgs(profile)
	if strings.Contains(cmd, "{args}") {
		cmd = strings.TrimSpace(strings.ReplaceAll(cmd, "{args}", args))
	} else if args != "" {
		cmd += " " + args
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, code, err := runner.Capture(ctx, c.ex, c.headTarget(), cmd)
	if err != nil {
		return fmt.Errorf("switch to %s: %w", profile, err)
	}
	if code != 0 {
		return fmt.Errorf("switch to %s failed (exit %d): %s", profile, code, strings.TrimSpace(out))
	}
	return nil
}

// The head's systemd unit writes the profile it is running to this file.
const activeProfileFile = "/var/lib/uniq/active-profile"

func (c *Controller) readActiveProfile(ctx context.Context) {
	if c.ex == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, code, err := runner.Capture(ctx, c.ex, c.headTarget(), "cat "+activeProfileFile)
	if err != nil {
		return
	}
	c.known = true
	if code == 0 {
		p := strings.TrimSpace(out)
		if c.cfg.Model(p) != nil {
			c.mu.Lock()
			c.st.Profile = p
			c.mu.Unlock()
		}
	}
}

func (c *Controller) fetchNodeInfo(ctx context.Context, name string) {
	n := c.cfg.Node(name)
	if n == nil || n.SSH == "" || c.ex == nil || c.OnNodeInfo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, code, err := runner.Capture(ctx, c.ex, n.SSH, "cat /etc/uniq/node.json")
	if err != nil || code != 0 {
		c.mu.Lock()
		c.infoGot[name] = false // try again next time it comes up
		c.mu.Unlock()
		return
	}
	var info map[string]any
	if json.Unmarshal([]byte(out), &info) == nil {
		c.OnNodeInfo(name, info)
	}
}

// ---------------------------------------------------------------- wake-on-lan

// Wake sends a Wake-on-LAN magic packet for the node.
func (c *Controller) Wake(name string) error {
	n := c.cfg.Node(name)
	if n == nil {
		return fmt.Errorf("no node %s", name)
	}
	if n.MAC == "" {
		return fmt.Errorf("%s has no MAC address in uniq.json", name)
	}
	pkt, err := MagicPacket(n.MAC)
	if err != nil {
		return err
	}
	conn, err := net.Dial("udp4", "255.255.255.255:9")
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write(pkt)
	return err
}

func MagicPacket(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return nil, fmt.Errorf("bad MAC address %q", mac)
	}
	p := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		p = append(p, 0xff)
	}
	for i := 0; i < 16; i++ {
		p = append(p, hw...)
	}
	return p, nil
}
