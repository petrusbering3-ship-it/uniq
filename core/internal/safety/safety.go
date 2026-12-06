// Package safety is the Go port of js/safety.js. Both decide what happens to a
// command before it runs, and testdata/vectors.json (generated from the JS)
// keeps them in agreement.
//
// Verdicts, strongest first:
//
//	block        on the never-run list. Never runs, in any mode.
//	root-confirm touches / (or its system folders) or Windows System32. Needs
//	             two separate yeses, in every mode.
//	ask          needs one approval.
//	run          runs without asking.
//
// It is a seatbelt for an AI that proposes commands, not a sandbox.
package safety

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	Block       = "block"
	RootConfirm = "root-confirm"
	Ask         = "ask"
	Run         = "run"
)

var Modes = []string{"ask", "auto", "bypass"}

type rule struct {
	re     *regexp.Regexp
	reason string
	source string
}

func compile(list [][2]string) []rule {
	out := make([]rule, len(list))
	for i, e := range list {
		out[i] = rule{regexp.MustCompile("(?i)" + e[0]), e[1], e[0]}
	}
	return out
}

var DefaultNever = [][2]string{
	{`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`, "Fork bomb: freezes the machine"},
	{`\bmkfs(\.\w+)?\b`, "Formats a disk"},
	{`\bdd\b[^\n]*\bof=/dev/(sd|nvme|hd|vd|mmcblk)`, "Writes raw data over a whole disk"},
	{`>\s*/dev/(sd|nvme|hd|vd)[a-z0-9]*\b`, "Overwrites a whole disk"},
	{`\bformat\s+[a-z]:`, "Formats a Windows drive"},
	{`\bdiskpart\b`, "Repartitions Windows disks"},
	{`\bwipefs\b`, "Erases disk signatures"},
	{`\bshred\b[^\n]*/dev/`, "Shreds a whole disk"},
	{`\bbcdedit\b`, "Changes the Windows boot setup"},
}

var LinuxProtected = []string{"bin", "boot", "dev", "etc", "lib", "lib32", "lib64", "libx32",
	"proc", "root", "sbin", "sys", "usr", "var", "snap", "srv", "opt"}

var readOnly = map[string]bool{}

func init() {
	for _, w := range []string{"ls", "dir", "cat", "type", "head", "tail", "less", "more", "grep", "rg", "find",
		"pwd", "echo", "whoami", "id", "uname", "hostname", "date", "df", "du", "free", "uptime",
		"ps", "top", "htop", "stat", "file", "wc", "sort", "uniq", "diff", "which", "where",
		"lscpu", "lsblk", "ip", "ifconfig", "ipconfig", "ping", "traceroute", "tracert", "dig",
		"nslookup", "whois", "nvidia-smi", "sensors", "journalctl", "history", "tree", "get-childitem",
		"get-content", "get-process", "test", "true", "cd", "python", "python3", "node", "go", "cargo",
		"npm", "pip", "restic", "git"} {
		readOnly[w] = true
	}
}

var risky = compile([][2]string{
	{`(^|[\s;&|(])(sudo|doas|su)\b`, "Runs as administrator"},
	{`(^|[\s;&|(])(rm|rmdir|del|erase|rd|remove-item|unlink|trash)\b`, "Deletes files"},
	{`(^|[\s;&|(])(mv|move|ren|rename)\b`, "Moves or renames files"},
	{`\b(chmod|chown|chgrp|icacls|takeown|attrib)\b`, "Changes permissions"},
	{`\bgit\s+push\b[^\n]*(--force|-f\b|--force-with-lease)`, "Force-pushes and rewrites shared history"},
	{`\bgit\s+(reset\s+--hard|clean\s+-[a-z]*f|checkout\s+--\s|restore\b|branch\s+-D)`, "Throws away work"},
	{`\bgit\s+push\b`, "Publishes commits"},
	{`\b(drop|truncate)\s+(table|database|schema)\b`, "Deletes database data"},
	{`\bdelete\s+from\b`, "Deletes database rows"},
	{`\b(shutdown|reboot|poweroff|halt|restart-computer|stop-computer)\b`, "Turns a machine off"},
	{`\b(kill|killall|pkill|taskkill|stop-process)\b`, "Stops running programs"},
	{`\b(systemctl|service|sc)\s+(stop|disable|mask|delete)\b`, "Stops system services"},
	{`\b(curl|wget|iwr|invoke-webrequest)\b[^\n]*\|\s*(sh|bash|zsh|iex|powershell|python3?)\b`, "Runs a script straight from the internet"},
	{`\b(apt|apt-get|dnf|yum|pacman|winget|choco|brew|snap)\s+(install|remove|purge|upgrade|uninstall)\b`, "Installs or removes software"},
	{`\bpip3?\s+(install|uninstall)\b`, "Installs or removes Python packages"},
	{`\bnpm\s+(install|uninstall|i|publish)\b`, "Installs, removes or publishes npm packages"},
	{`\b(crontab\s+-r|reg\s+(add|delete)|set-itemproperty|new-itemproperty)\b`, "Changes system settings"},
	{`\b(iptables|ufw|nft|netsh)\b`, "Changes the firewall or network"},
	{`\b(hydra|medusa|ncrack|john|hashcat|crackmapexec|netexec)\b`, "Attacks passwords"},
	{`\b(sqlmap|msfconsole|msfvenom|metasploit|responder|bettercap|ettercap|aireplay-ng|mdk4)\b`, "Runs an exploit or attack tool"},
	{`\bnmap\b[^\n]*(--script|-A\b|-sU|-T5|--script-args)`, "Runs an intrusive scan"},
	{`\b(nikto|gobuster|ffuf|feroxbuster|dirb|wfuzz|wpscan)\b`, "Hammers a web server with requests"},
	{`(^|[^<])>\s*[^&\s|]`, "Overwrites a file"},
	{`\bsed\s+-i\b`, "Edits files in place"},
	{`\btee\b`, "Writes to a file"},
	{`\b(truncate|fallocate)\b`, "Changes file sizes"},
	{`\bdocker\s+(rm|rmi|system\s+prune|volume\s+rm)\b`, "Deletes containers or data"},
	{`\bmigrate\b`, "Runs a database migration"},
	{`(^|[\s;&|(])(python3?|node|perl|ruby)\s+(-c|-e|[^-\s])`, "Runs a script or inline code"},
	{`\bfind\b[^\n]*\s-delete\b`, "Deletes files"},
	{`\b(npm|pnpm|yarn)\s+(run|exec|start|test)\b|\b(go|cargo)\s+run\b`, "Runs a project's scripts"},
})

var defaultNever = compile(DefaultNever)

var tokRe = regexp.MustCompile(`"([^"]*)"|'([^']*)'|(\S+)`)

// Tokenize splits a command line into tokens, honouring simple quotes.
func Tokenize(cmd string) []string {
	var out []string
	for _, m := range tokRe.FindAllStringSubmatchIndex(cmd, -1) {
		switch {
		case m[2] >= 0:
			out = append(out, cmd[m[2]:m[3]])
		case m[4] >= 0:
			out = append(out, cmd[m[4]:m[5]])
		default:
			out = append(out, cmd[m[6]:m[7]])
		}
	}
	return out
}

var candSplit = regexp.MustCompile(`[;&|()<>]+|=`)

func pathCandidates(cmd string) []string {
	var c []string
	for _, t := range Tokenize(cmd) {
		for _, p := range candSplit.Split(t, -1) {
			if p != "" {
				c = append(c, p)
			}
		}
	}
	return c
}

var (
	slashes  = regexp.MustCompile(`\\+`)
	sys32    = regexp.MustCompile(`(^|\\)(%systemroot%|%windir%|\$env:windir|\$env:systemroot|[a-z]:\\windows|\\windows|windows)\\(system32|syswow64|sysnative)(\\|$)`)
	quoteEnd = regexp.MustCompile(`^["']|["']$`)
	multiSl  = regexp.MustCompile(`/+`)
	dotStart = regexp.MustCompile(`^/\.\.?/`)
)

// ProtectedPathReason returns why p is inside a protected root, or "".
func ProtectedPathReason(p string) string { return protectedPathReason(p, LinuxProtected) }

func protectedPathReason(p string, linuxProtected []string) string {
	if p == "" {
		return ""
	}
	raw := quoteEnd.ReplaceAllString(p, "")
	w := strings.ToLower(slashes.ReplaceAllString(strings.ReplaceAll(raw, "/", `\`), `\`))
	if sys32.MatchString(w) {
		return "Windows System32"
	}
	if !strings.HasPrefix(raw, "/") {
		return ""
	}
	clean := multiSl.ReplaceAllString(raw, "/")
	if clean == "/" || clean == "/*" || clean == "/." || clean == "/.." || dotStart.MatchString(clean) {
		return "the / root folder"
	}
	first := strings.Split(clean, "/")[1]
	if first == "*" || first == ".*" {
		return "the / root folder"
	}
	for _, d := range linuxProtected {
		if d == first {
			return "/" + first + " (part of the / root folder)"
		}
	}
	return ""
}

var (
	envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	pathPart  = regexp.MustCompile(`^.*[\\/]`)
	segSplit  = regexp.MustCompile(`&&|\|\||[;|\n]`)
)

func firstWord(seg string) string {
	t := Tokenize(strings.TrimSpace(seg))
	for len(t) > 0 && envAssign.MatchString(t[0]) {
		t = t[1:]
	}
	if len(t) == 0 {
		return ""
	}
	w := strings.ToLower(t[0])
	w = pathPart.ReplaceAllString(w, "")
	return strings.TrimSuffix(w, ".exe")
}

func segments(cmd string) []string {
	var out []string
	for _, s := range segSplit.Split(cmd, -1) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type Options struct {
	Mode        string
	Never       [][2]string // custom never-run list; nil = default
	AllowAlways []string    // exact commands the user chose "Always allow" for
}

type Result struct {
	Verdict    string   `json:"verdict"`
	Reasons    []string `json:"reasons"`
	Risky      bool     `json:"risky"`
	RootReason string   `json:"rootReason,omitempty"`
	BlockedBy  string   `json:"blockedBy,omitempty"`
	Mode       string   `json:"mode"`
}

func validMode(m string) string {
	for _, x := range Modes {
		if x == m {
			return m
		}
	}
	return "ask"
}

var netTools = map[string]bool{"nmap": true, "curl": true, "wget": true, "ssh": true, "scp": true, "nc": true, "netcat": true}

func Classify(command string, o Options) Result {
	mode := validMode(o.Mode)
	cmd := strings.TrimSpace(command)
	r := Result{Verdict: Run, Reasons: []string{}, Mode: mode}
	if cmd == "" {
		r.Verdict, r.BlockedBy, r.Reasons = Block, "empty", []string{"Empty command"}
		return r
	}
	never := defaultNever
	if o.Never != nil {
		never = compile(o.Never)
	}
	for _, n := range never {
		if n.re.MatchString(cmd) {
			r.Verdict, r.BlockedBy = Block, n.source
			r.Reasons = append(r.Reasons, n.reason)
			return r
		}
	}
	for _, c := range pathCandidates(cmd) {
		if why := protectedPathReason(c, LinuxProtected); why != "" {
			r.RootReason = why
			break
		}
	}
	has := func(s string) bool {
		for _, x := range r.Reasons {
			if x == s {
				return true
			}
		}
		return false
	}
	for _, k := range risky {
		if k.re.MatchString(cmd) && !has(k.reason) {
			r.Reasons = append(r.Reasons, k.reason)
		}
	}
	var unknown []string
	for _, s := range segments(cmd) {
		if w := firstWord(s); w != "" && !readOnly[w] {
			unknown = append(unknown, w)
		}
	}
	if len(unknown) > 0 && len(r.Reasons) == 0 {
		known := ""
		for _, w := range unknown {
			if netTools[w] {
				known = w
				break
			}
		}
		if known != "" {
			r.Reasons = append(r.Reasons, "Reaches other machines on the network ("+known+")")
		} else {
			r.Reasons = append(r.Reasons, "Runs a program Uniq has no rule for ("+unknown[0]+")")
		}
	}
	r.Risky = len(r.Reasons) > 0
	if r.RootReason != "" {
		r.Verdict = RootConfirm
		r.Reasons = append([]string{"Touches " + r.RootReason}, r.Reasons...)
		return r
	}
	for _, a := range o.AllowAlways {
		if a == cmd {
			r.Verdict = Run
			r.Reasons = append(r.Reasons, "You chose Always allow for this command")
			return r
		}
	}
	switch mode {
	case "ask":
		r.Verdict = Ask
	case "auto":
		if r.Risky {
			r.Verdict = Ask
		} else {
			r.Verdict = Run
		}
	default:
		r.Verdict = Run
	}
	return r
}

// ---------------------------------------------------------------- root gate

// RootGate tracks one request to touch the protected root: two yeses from two
// different menus within two minutes. The grant covers this one command, once.
type RootGate struct {
	ID        string
	Command   string
	Step      int // 0 nothing yet, 1 first yes, 2 granted, -1 refused or expired
	FirstMenu string
	Created   time.Time
	Used      bool
}

const GateTTL = 2 * time.Minute

func (g *RootGate) Yes(menu string, now time.Time) int {
	if g.Step == 2 || g.Step == -1 {
		return g.Step
	}
	if now.Sub(g.Created) > GateTTL {
		g.Step = -1
		return g.Step
	}
	if g.Step == 0 {
		g.Step, g.FirstMenu = 1, menu
		return g.Step
	}
	if menu != g.FirstMenu {
		g.Step = 2
	}
	return g.Step
}

func (g *RootGate) No() { g.Step = -1 }

// Gates holds open root requests.
type Gates struct {
	mu sync.Mutex
	m  map[string]*RootGate
	n  int
}

func NewGates() *Gates { return &Gates{m: map[string]*RootGate{}} }

func (g *Gates) Open(command string, now time.Time) *RootGate {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	id := "g" + now.Format("150405") + "-" + itoa(g.n)
	gate := &RootGate{ID: id, Command: strings.TrimSpace(command), Created: now}
	g.m[id] = gate
	for k, v := range g.m { // drop stale gates
		if now.Sub(v.Created) > 10*time.Minute {
			delete(g.m, k)
		}
	}
	return gate
}

// Get returns a copy of gate id (nil if none): the gate itself is only
// changed under the lock, through Yes, No and Consume.
func (g *Gates) Get(id string) *RootGate {
	g.mu.Lock()
	defer g.mu.Unlock()
	if gate := g.m[id]; gate != nil {
		c := *gate
		return &c
	}
	return nil
}

// Yes records a yes from menu on gate id; -1 if there is no such gate.
func (g *Gates) Yes(id, menu string, now time.Time) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if gate := g.m[id]; gate != nil {
		return gate.Yes(menu, now)
	}
	return -1
}

// No refuses gate id.
func (g *Gates) No(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if gate := g.m[id]; gate != nil {
		gate.No()
	}
}

// Consume returns true once if gate id is granted for exactly this command.
func (g *Gates) Consume(id, command string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	gate := g.m[id]
	if gate == nil || gate.Step != 2 || gate.Used || gate.Command != strings.TrimSpace(command) || now.Sub(gate.Created) > GateTTL+time.Minute {
		return false
	}
	gate.Used = true
	return true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
