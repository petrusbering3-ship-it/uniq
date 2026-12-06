package memory

// Seed is what Uniq already knows from planning the cluster. Saving it is
// idempotent: existing entries with the same value are left alone, and values
// a project changed since are not overwritten (that would be a conflict).
var Seed = []SaveRequest{
	// pc
	{Kind: Fact, Subject: "pc", Key: "cpu", Value: "Intel i5-10400F (6 cores / 12 threads)"},
	{Kind: Fact, Subject: "pc", Key: "ram", Value: "16 GB, one stick Corsair Vengeance LPX DDR4-3000 CL16"},
	{Kind: Fact, Subject: "pc", Key: "gpu", Value: "NVIDIA RTX 2060, 6 GB VRAM"},
	{Kind: Fact, Subject: "pc", Key: "storage", Value: "1 TB SSD"},
	{Kind: Decision, Subject: "pc", Key: "os", Value: "Dual boot: Windows 11 (gaming) + Debian minimal (cluster node)",
		Why: "In Debian nearly all RAM and the GPU go to the model; in Windows the PC simply leaves the pool"},
	{Kind: Decision, Subject: "pc", Key: "role", Value: "Strongest node: GPU layers + RAM when booted into Debian. Out of the pool while in Windows"},
	{Kind: Fact, Subject: "pc", Key: "network", Value: "One Ethernet port, wired to the router"},
	// box
	{Kind: Fact, Subject: "box", Key: "hardware", Value: "ThinkPad box (RAM donor node)"},
	{Kind: Decision, Subject: "box", Key: "os", Value: "Debian minimal (was Kali, gets wiped)"},
	{Kind: Decision, Subject: "box", Key: "role", Value: "Always-on node. Runs llama-server (the head) and an rpc-server"},
	{Kind: Todo, Subject: "box", Key: "specs", Value: "CPU and RAM unknown. Ask the user, or read them from the node once it runs Debian"},
	// laptop
	{Kind: Fact, Subject: "laptop", Key: "hardware", Value: "AI laptop (RAM donor node)"},
	{Kind: Decision, Subject: "laptop", Key: "os", Value: "Debian minimal (was a Hackintosh, gets wiped)"},
	{Kind: Todo, Subject: "laptop", Key: "specs", Value: "CPU and RAM unknown. Ask the user, or read them from the node once it runs Debian"},
	// mgmt
	{Kind: Fact, Subject: "mgmt", Key: "os", Value: "Windows 11"},
	{Kind: Fact, Subject: "mgmt", Key: "role", Value: "Management laptop. Runs the Uniq app and uniq-core. Not part of the RAM pool"},
	// network
	{Kind: Fact, Subject: "network", Key: "wiring", Value: "Every node has one Ethernet port; all wired to the router (maybe via a relay router)"},
	{Kind: Todo, Subject: "network", Key: "router-ports", Value: "Number of free Ethernet ports on the router is unknown"},
	{Kind: Decision, Subject: "network", Key: "addressing", Value: "Nodes are reached by mDNS name (pc.local, box.local, laptop.local), set by setup-node.sh; no IPs in uniq.json",
		Why: "Nothing to look up or type in"},
	{Kind: Decision, Subject: "network", Key: "wake-on-lan", Value: "Skipped: no MAC addresses in uniq.json, no Wake button", Why: "The user chose to skip it"},
	// cluster + model
	{Kind: Decision, Subject: "cluster", Key: "engine", Value: "llama.cpp RPC: llama-server on the box, rpc-server on every node, layers split across them"},
	{Kind: Decision, Subject: "cluster", Key: "big-model", Value: "huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF, file ...-Q4_K.gguf (16.8 GB; the repo has no file named Q4_K_M), English"},
	{Kind: Decision, Subject: "cluster", Key: "small-model", Value: "Qwen/Qwen3-8B-GGUF, Qwen3-8B-Q4_K_M.gguf (5 GB), on box + laptop while the PC is in Windows"},
	{Kind: Decision, Subject: "cluster", Key: "auto-switch", Value: "Big model when the PC is in Debian and free; small model on box + laptop when the PC is in Windows",
		Why: "So the PC can still be used for games and YouTube"},
	{Kind: Decision, Subject: "cluster", Key: "swap", Value: "3 GB swap file per node as a last resort only"},
	{Kind: Decision, Subject: "cluster", Key: "kv-cache", Value: "q8_0 KV cache, prompt caching on, draft model for speculative decoding later"},
	{Kind: Decision, Subject: "cluster", Key: "ram-upgrade", Value: "On hold: measure first. Candidate: Innovation IT 16 GB DDR4-3200 CL16, about 984 kr at Proshop; budget 800 DKK"},
	// uniq
	{Kind: Decision, Subject: "uniq", Key: "backend-language", Value: "Go", Why: "Single binary for Debian and Windows, fast builds, stdlib covers HTTP/concurrency; llama.cpp does the heavy compute so Rust's speed would not show"},
	{Kind: Decision, Subject: "uniq", Key: "ui", Value: "Plain HTML/CSS/JS, no framework, also ships as one self-contained HTML file"},
	{Kind: Decision, Subject: "uniq", Key: "repo", Value: "github.com/petrusbering3-ship-it/uniq (moved out of fable-stuff)"},
	{Kind: Decision, Subject: "uniq", Key: "safety", Value: "Ask / Auto / Bypass modes. Never-run list always blocks. / and System32 need two yeses in two separate menus, in every mode"},
	{Kind: Decision, Subject: "uniq", Key: "windows-app", Value: "uniq.exe: tray app with uniq-core inside, opens the UI in an Edge app window, installs itself to %LOCALAPPDATA%\\Programs\\Uniq, ssh key ~/.ssh/uniq_ed25519, MCP uniq-memory",
		Why: "One double-click on the management laptop instead of a terminal and an HTML file"},
	{Kind: Decision, Subject: "uniq", Key: "pentest", Value: "Pentest mode only acts on targets the user is authorized to test (per-session scope)"},
	// preferences
	{Kind: Preference, Subject: "user", Key: "language", Value: "Answer in the language the user writes in (English or Danish)"},
	{Kind: Preference, Subject: "user", Key: "guides", Value: "No step-by-step guides for routine things like dual booting. The user is experienced; just do it or list what matters"},
	{Kind: Preference, Subject: "user", Key: "memory", Value: "Save more to memory by default: machine facts, changes made, decisions and why. Check memory before changing a machine"},
	{Kind: Preference, Subject: "user", Key: "save-triggers", Value: "\"save this\", \"remember this\", \"gem det her\", \"husk det\" mean: save to memory now"},
}

// ApplySeed saves the seed. Returns how many entries were newly created.
func ApplySeed(b Backend, project string) (int, error) {
	n := 0
	for _, r := range Seed {
		r.Project = project
		res, err := b.Save(r)
		if err != nil {
			return n, err
		}
		if res.Status == Created {
			n++
		}
	}
	return n, nil
}
