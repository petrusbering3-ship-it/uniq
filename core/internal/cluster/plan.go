package cluster

import (
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"

	"uniq/internal/config"
	"uniq/internal/stats"
)

// Reserve is memory left alone on each device for the OS, llama-server and CUDA.
const (
	reserveRAMGB  = 1.5
	reserveHeadGB = 2.5 // the head also runs llama-server itself
	reserveGPUGB  = 0.6
	swapGB        = 3.0 // setup-node.sh makes a 3 GB swap file per node
)

// Slot is one rpc-server: one device the model's layers can go on.
type Slot struct {
	Endpoint string  `json:"endpoint"` // host:port as llama-server dials it
	Node     string  `json:"node"`
	Kind     string  `json:"kind"`     // gpu or ram
	UsableGB float64 `json:"usableGB"` // what it can hold
	ShareGB  float64 `json:"shareGB"`  // what it gets
}

// Plan is how a model is spread over the cluster.
type Plan struct {
	Profile string  `json:"profile"`
	NeedGB  float64 `json:"needGB"`
	HaveGB  float64 `json:"haveGB"`
	Known   bool    `json:"known"` // every node's memory is known
	Fits    bool    `json:"fits"`
	// SwapOnly: it only fits by spilling into the swap files (very slow).
	SwapOnly bool   `json:"swapOnly"`
	Slots    []Slot `json:"slots"`
	Note     string `json:"note"`
}

// RPCList and Split are what llama-server gets: --rpc and --tensor-split, in the same order.
func (p Plan) RPCList() string {
	var a []string
	for _, s := range p.Slots {
		a = append(a, s.Endpoint)
	}
	return strings.Join(a, ",")
}

func (p Plan) Split() string {
	var a []string
	for _, s := range p.Slots {
		a = append(a, strconv.FormatFloat(math.Round(s.ShareGB*10)/10, 'f', -1, 64))
	}
	return strings.Join(a, ",")
}

// MakePlan spreads model m over the nodes it needs. mem holds the last stats
// seen per node (nil when unknown). The GPU is filled first because it is by
// far the fastest; the rest goes to RAM in proportion to what each node has.
func MakePlan(cfg *config.Config, m config.Model, mem map[string]*stats.Node) Plan {
	p := Plan{Profile: m.Profile, NeedGB: m.SizeGB + m.OverheadGB, Known: true}
	for _, name := range m.Needs {
		n := cfg.Node(name)
		if n == nil {
			continue
		}
		host := n.Host
		reserve := reserveRAMGB
		if name == cfg.Head {
			host = "127.0.0.1" // llama-server runs on the head, so its own rpc-server is local
			reserve = reserveHeadGB
		}
		st := mem[name]
		if st == nil && cfg.IsOptional(name) {
			continue // not up (or not installed): the model is split over the others
		}
		if st == nil {
			p.Known = false
		}
		ports := n.RPCPorts
		if len(ports) >= 2 && st != nil && len(st.GPUs) > 0 {
			// setup-node.sh: first port = the GPU, second = system RAM
			g := st.GPUs[0]
			p.Slots = append(p.Slots, Slot{Endpoint: ep(host, ports[0]), Node: name, Kind: "gpu", UsableGB: pos(float64(g.MemTotalMB)/1024 - reserveGPUGB)})
			ports = ports[1:]
		} else if len(ports) >= 2 && n.DualBoot {
			ports = ports[1:] // GPU size unknown until the pc reports; RAM only for now
			p.Known = false
		}
		for _, port := range ports[:min(1, len(ports))] {
			usable := 0.0
			if st != nil {
				usable = pos(float64(st.MemTotalMB)/1024 - reserve)
			}
			p.Slots = append(p.Slots, Slot{Endpoint: ep(host, port), Node: name, Kind: "ram", UsableGB: usable})
		}
	}
	for _, s := range p.Slots {
		p.HaveGB += s.UsableGB
	}
	p.HaveGB = round1(p.HaveGB)
	if !p.Known {
		p.Fits = true // do not hold a model back on a guess
		p.Note = "memory of some nodes not known yet; using llama-server's even split"
		return p
	}
	if m.SizeGB <= 0 {
		p.Fits = true
		p.Note = "model size not set in uniq.json"
		return p
	}
	need := p.NeedGB
	p.Fits = p.HaveGB >= need
	if !p.Fits {
		ram := 0
		for _, s := range p.Slots {
			if s.Kind == "ram" {
				ram++
			}
		}
		p.SwapOnly = p.HaveGB+swapGB*float64(ram) >= need
	}
	// GPU first
	left := need
	for i := range p.Slots {
		if p.Slots[i].Kind == "gpu" {
			p.Slots[i].ShareGB = math.Min(p.Slots[i].UsableGB, left)
			left -= p.Slots[i].ShareGB
		}
	}
	ramTotal := 0.0
	for _, s := range p.Slots {
		if s.Kind == "ram" {
			ramTotal += s.UsableGB
		}
	}
	for i := range p.Slots {
		if p.Slots[i].Kind == "ram" && ramTotal > 0 {
			p.Slots[i].ShareGB = round1(left * p.Slots[i].UsableGB / ramTotal)
		}
		p.Slots[i].ShareGB = round1(p.Slots[i].ShareGB)
	}
	switch {
	case p.Fits:
		p.Note = fmt.Sprintf("fits: needs %.1f GB, the cluster has %.1f GB", need, p.HaveGB)
	case p.SwapOnly:
		p.Note = fmt.Sprintf("only fits with swap (slow): needs %.1f GB, the cluster has %.1f GB", need, p.HaveGB)
	default:
		p.Note = fmt.Sprintf("does not fit: needs %.1f GB, the cluster has %.1f GB", need, p.HaveGB)
	}
	return p
}

func ep(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
func pos(v float64) float64 {
	if v < 0 {
		return 0
	}
	return round1(v)
}
func round1(v float64) float64 { return math.Round(v*10) / 10 }
