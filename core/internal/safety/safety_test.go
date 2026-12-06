package safety

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

// The Go port must give exactly the JS verdicts and reasons.
// Regenerate the vectors with: node tests/make-safety-vectors.js
func TestParityWithJS(t *testing.T) {
	b, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vs []struct {
		Command, Mode, Verdict string
		Reasons                []string
		RootReason             *string
	}
	if err := json.Unmarshal(b, &vs); err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		r := Classify(v.Command, Options{Mode: v.Mode})
		if r.Verdict != v.Verdict {
			t.Errorf("%q in %s: go=%s js=%s", v.Command, v.Mode, r.Verdict, v.Verdict)
		}
		if !reflect.DeepEqual(r.Reasons, v.Reasons) {
			t.Errorf("%q in %s reasons:\n go=%v\n js=%v", v.Command, v.Mode, r.Reasons, v.Reasons)
		}
		want := ""
		if v.RootReason != nil {
			want = *v.RootReason
		}
		if r.RootReason != want {
			t.Errorf("%q rootReason go=%q js=%q", v.Command, r.RootReason, want)
		}
	}
	if len(vs) < 200 {
		t.Fatal("too few vectors")
	}
}

func TestRootGateNeedsTwoMenus(t *testing.T) {
	now := time.Now()
	g := NewGates()
	gate := g.Open("rm -rf /etc/x", now)
	gate.Yes("dialog", now)
	if gate.Yes("dialog", now) != 1 {
		t.Fatal("same menu twice must not grant")
	}
	if gate.Yes("sheet", now) != 2 {
		t.Fatal("second menu should grant")
	}
	if g.Consume(gate.ID, "rm -rf /etc/y", now) {
		t.Fatal("grant is for one exact command")
	}
	if !g.Consume(gate.ID, "rm -rf /etc/x", now) || g.Consume(gate.ID, "rm -rf /etc/x", now) {
		t.Fatal("grant must work exactly once")
	}
	late := g.Open("ls /", now)
	if late.Yes("dialog", now.Add(3*time.Minute)) != -1 {
		t.Fatal("expired gate should refuse")
	}
}

func TestScope(t *testing.T) {
	cases := []struct {
		cmd       string
		ok, asked bool
	}{
		{"nmap -sV 192.168.50.0/24", true, false},
		{"nmap -sV 192.168.50.7", true, false},
		{"nmap -sV 192.168.0.0/16", false, false},
		{"nmap 10.0.0.1", false, false},
		{"ping 192.168.50.1 && nmap 8.8.8.8", false, false},
		{"nikto -h router.lan", true, true},
		{"cat report.md", true, false},
	}
	for _, c := range cases {
		ok, ask, why := ScopeCheck(c.cmd, "192.168.50.0/24")
		if ok != c.ok || ask != c.asked {
			t.Errorf("%q: ok=%v ask=%v (%s)", c.cmd, ok, ask, why)
		}
	}
	if ok, _, _ := ScopeCheck("nmap 192.168.50.1", ""); ok {
		t.Fatal("no scope must refuse")
	}
}
