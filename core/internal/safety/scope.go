package safety

import (
	"net"
	"regexp"
	"strings"
)

var ipRe = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?:/\d{1,2})?\b`)

// ScopeCheck decides whether a pentest command stays inside the session's
// authorized scope (comma-separated CIDRs or IPs, e.g. "192.168.50.0/24").
// Every IP or range in the command must fall inside the scope. A command that
// reaches the network by hostname cannot be checked, so it needs an approval.
//
//	ok=false             -> never run (target outside scope)
//	ok=true, needsAsk    -> run only after the user approves
func ScopeCheck(cmd, scope string) (ok bool, needsAsk bool, reason string) {
	var nets []*net.IPNet
	for _, s := range strings.Split(scope, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			s += "/32"
		}
		if _, n, err := net.ParseCIDR(s); err == nil {
			nets = append(nets, n)
		}
	}
	if len(nets) == 0 {
		return false, false, "This session has no authorized scope. Set one before running anything against the network."
	}
	inside := func(ip net.IP) bool {
		for _, n := range nets {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}
	found := ipRe.FindAllString(cmd, -1)
	for _, f := range found {
		if strings.Contains(f, "/") {
			ip, n, err := net.ParseCIDR(f)
			if err != nil {
				return false, false, f + " is not a valid range"
			}
			// the whole range must be inside: check first and last address
			last := make(net.IP, len(n.IP))
			for i := range n.IP {
				last[i] = n.IP[i] | ^n.Mask[i]
			}
			if !inside(ip.Mask(n.Mask)) || !inside(last) {
				return false, false, f + " is outside the authorized scope (" + scope + ")"
			}
			continue
		}
		ip := net.ParseIP(f)
		if ip == nil {
			return false, false, f + " is not a valid address"
		}
		if !inside(ip) {
			return false, false, f + " is outside the authorized scope (" + scope + ")"
		}
	}
	if len(found) == 0 {
		w := ""
		for _, s := range segments(cmd) {
			if fw := firstWord(s); netTools[fw] || isScanner(fw) {
				w = fw
				break
			}
		}
		if w != "" {
			return true, true, w + " targets a hostname, which Uniq can't check against the scope. Approve only if it is yours to test."
		}
	}
	return true, false, ""
}

func isScanner(w string) bool {
	switch w {
	case "nikto", "gobuster", "ffuf", "feroxbuster", "dirb", "wfuzz", "wpscan", "sqlmap", "hydra", "masscan", "rustscan", "enum4linux", "smbclient", "snmpwalk":
		return true
	}
	return false
}
