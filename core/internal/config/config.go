// Package config loads uniq.json, the one file that describes the cluster.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type Node struct {
	Name string `json:"name"`
	// Host is the node's name on the LAN (pc.local) or its IP.
	Host string `json:"host"`
	// MAC enables Wake-on-LAN from the management laptop. Optional.
	MAC string `json:"mac,omitempty"`
	// SSH target for running commands, e.g. "uniq@box.local". Empty = no remote commands.
	SSH string `json:"ssh,omitempty"`
	// RPCPorts are the llama.cpp rpc-server ports on this node.
	// The pc runs two: one for the GPU (CUDA) and one for its system RAM.
	RPCPorts []int `json:"rpcPorts"`
	// DualBoot marks the pc: unreachable usually means "booted into Windows", not broken.
	DualBoot bool `json:"dualBoot,omitempty"`
}

type Model struct {
	Name string `json:"name"`
	// Profile is the systemd instance on the head node: uniq-llama@<profile>.
	Profile string `json:"profile"`
	// Needs are the nodes whose rpc-servers this model is split across.
	Needs []string `json:"needs"`
	// SizeGB is the model file; OverheadGB the KV cache and buffers on top.
	// uniq-core uses them to split the layers and to check the model fits.
	SizeGB     float64 `json:"sizeGB,omitempty"`
	OverheadGB float64 `json:"overheadGB,omitempty"`
}

type Duration struct{ time.Duration }

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

type Config struct {
	// Listen address for the HTTP API. Keep it on 127.0.0.1 unless Token is set.
	Listen string `json:"listen"`
	// Token is required on every request when set. Needed for phone access.
	Token string `json:"token,omitempty"`
	// DataDir holds memory.json, tasks.json and chats.json.
	DataDir string `json:"dataDir,omitempty"`
	Nodes   []Node `json:"nodes"`
	// Head is the node running llama-server (the one that splits layers across rpc-servers).
	Head string `json:"head"`
	// LlamaURL overrides http://<head host>:8080 (handy for tests and single-PC use).
	LlamaURL  string `json:"llamaUrl,omitempty"`
	LlamaPort int    `json:"llamaPort"`
	Big       Model  `json:"big"`
	Small     Model  `json:"small"`
	// AutoSwitch picks the big model when every node it needs is up, otherwise the small one.
	AutoSwitch bool     `json:"autoSwitch"`
	CheckEvery Duration `json:"checkEvery"`
	// UpChecks: how many healthy checks in a row before switching up to the big model.
	UpChecks int `json:"upChecks"`
	// SwitchCommand runs on the head node to load a profile. {profile} is replaced,
	// and {args} by the layer split (--rpc ... --split ...) when memory is known.
	SwitchCommand string `json:"switchCommand"`
	// SystemPrompt is a file with the base system prompt. Empty = built-in.
	SystemPrompt string `json:"systemPrompt,omitempty"`
	// CommandTimeout caps one command run.
	CommandTimeout Duration `json:"commandTimeout"`
	// SSHKey is the private key used for commands on nodes. The installer sets it.
	SSHKey string `json:"sshKey,omitempty"`
	// Project name used when uniq-core itself writes to memory.
	Project string `json:"project"`
}

func Default() *Config {
	return &Config{
		Listen: "127.0.0.1:7777",
		Nodes: []Node{
			// setup-node.sh names each node and turns on mDNS, so these names work without IPs
			{Name: "pc", Host: "pc.local", SSH: "uniq@pc.local", RPCPorts: []int{50052, 50053}, DualBoot: true},
			{Name: "box", Host: "box.local", SSH: "uniq@box.local", RPCPorts: []int{50052}},
			{Name: "laptop", Host: "laptop.local", SSH: "uniq@laptop.local", RPCPorts: []int{50052}},
		},
		Head:           "box",
		LlamaPort:      8080,
		Big:            Model{Name: "Qwen 27B", Profile: "big", Needs: []string{"pc", "box", "laptop"}, SizeGB: 16.8, OverheadGB: 2.5},
		Small:          Model{Name: "small model", Profile: "small", Needs: []string{"box", "laptop"}, SizeGB: 5.0, OverheadGB: 1.5},
		AutoSwitch:     true,
		CheckEvery:     Duration{10 * time.Second},
		UpChecks:       3,
		SwitchCommand:  "sudo /usr/local/bin/uniq-switch {profile} {args}",
		CommandTimeout: Duration{10 * time.Minute},
		Project:        "uniq",
	}
}

// DataDir: %APPDATA%\uniq on Windows, $XDG_DATA_HOME/uniq or ~/.local/share/uniq elsewhere.
// UNIQ_DATA overrides both.
func DefaultDataDir() string {
	if d := os.Getenv("UNIQ_DATA"); d != "" {
		return d
	}
	if runtime.GOOS == "windows" {
		if a := os.Getenv("APPDATA"); a != "" {
			return filepath.Join(a, "uniq")
		}
	}
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "uniq")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "uniq")
}

// Load reads path. A missing file gives the defaults.
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			// Decoding into the example nodes would keep their fields (ssh, mac)
			// wherever the file leaves them out, so start the lists empty.
			var probe map[string]json.RawMessage
			json.Unmarshal(b, &probe)
			if _, ok := probe["nodes"]; ok {
				c.Nodes = nil
			}
			if err := json.Unmarshal(b, c); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
		}
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir()
	}
	return c, c.Validate()
}

func (c *Config) Validate() error {
	seen := map[string]bool{}
	for _, n := range c.Nodes {
		if n.Name == "" || n.Host == "" {
			return errors.New("every node needs a name and a host")
		}
		if seen[n.Name] {
			return fmt.Errorf("node %s is listed twice", n.Name)
		}
		seen[n.Name] = true
	}
	for _, m := range []Model{c.Big, c.Small} {
		for _, n := range m.Needs {
			if !seen[n] {
				return fmt.Errorf("model %s needs node %s, which is not in nodes", m.Name, n)
			}
		}
	}
	if c.Head != "" && !seen[c.Head] {
		return fmt.Errorf("head %s is not in nodes", c.Head)
	}
	host := strings.Split(c.Listen, ":")[0]
	if c.Token == "" && host != "127.0.0.1" && host != "localhost" && host != "::1" && host != "[::1]" {
		return errors.New("listening beyond this machine needs a token (anyone on the network could run commands)")
	}
	if c.UpChecks < 1 {
		c.UpChecks = 1
	}
	if c.CheckEvery.Duration <= 0 {
		c.CheckEvery.Duration = 10 * time.Second
	}
	if c.CommandTimeout.Duration <= 0 {
		c.CommandTimeout.Duration = 10 * time.Minute
	}
	return nil
}

func (c *Config) Node(name string) *Node {
	for i := range c.Nodes {
		if c.Nodes[i].Name == name {
			return &c.Nodes[i]
		}
	}
	return nil
}

func (c *Config) LlamaBase() string {
	if c.LlamaURL != "" {
		return strings.TrimRight(c.LlamaURL, "/")
	}
	if h := c.Node(c.Head); h != nil {
		return fmt.Sprintf("http://%s:%d", h.Host, c.LlamaPort)
	}
	return fmt.Sprintf("http://127.0.0.1:%d", c.LlamaPort)
}

// Example is written by `uniq-core init`.
func Example() []byte {
	b, _ := json.MarshalIndent(Default(), "", "  ")
	return b
}
