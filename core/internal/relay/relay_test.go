package relay

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.20":           "http://192.168.1.20:7778",
		"laptop.local:9000":      "http://laptop.local:9000",
		"http://10.0.0.5:7778/x": "http://10.0.0.5:7778",
	} {
		u, err := ParseTarget(in)
		if err != nil || u.String() != want {
			t.Errorf("%s: %v %v", in, u, err)
		}
	}
	for _, bad := range []string{"", "https://x", "ftp://x"} {
		if _, err := ParseTarget(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRelayForwardsAndStreams(t *testing.T) {
	laptop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Host != "pi.tail.ts.net:8443" || r.Header.Get("X-Forwarded-Host") != "pi.tail.ts.net:8443" {
			http.Error(w, "headers lost: "+r.Host, 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "data: %d\n\n", i)
			w.(http.Flusher).Flush()
			// a long gap, so only streaming can deliver the first event in time;
			// ends early when the client hangs up
			select {
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}))
	defer laptop.Close()
	u, _ := ParseTarget(laptop.URL)
	pi := httptest.NewServer(Handler(u))
	defer pi.Close()
	req, _ := http.NewRequest("GET", pi.URL+"/api/chat", nil)
	req.Host = "pi.tail.ts.net:8443"
	req.Header.Set("Authorization", "Bearer tok")
	start := time.Now()
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode != 200 {
		t.Fatalf("status %s", r.Status)
	}
	sc := bufio.NewScanner(r.Body)
	sc.Scan()
	if first := time.Since(start); sc.Text() != "data: 0" || first > 2*time.Second {
		t.Fatalf("first event %q after %v: not streamed", sc.Text(), first)
	}
	r.Body.Close()

	// laptop off: a clear message, not a hang
	laptop.Close()
	r, err = http.Get(pi.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 502 {
		t.Fatalf("laptop off: %d", r.StatusCode)
	}
}

func TestDNSNameAndUnit(t *testing.T) {
	n, err := DNSName([]byte(`{"Self":{"DNSName":"pi.tail1234.ts.net."}}`))
	if err != nil || n != "pi.tail1234.ts.net" {
		t.Fatal(n, err)
	}
	if _, err := DNSName([]byte(`{"Self":{}}`)); err == nil {
		t.Fatal("empty name accepted")
	}
	u, _ := ParseTarget("192.168.1.20")
	if unit := Unit("/usr/local/bin/uniq-core", DefaultListen, u, false); !strings.Contains(unit, "ExecStart=/usr/local/bin/uniq-core relay -listen 127.0.0.1:7779 -to http://192.168.1.20:7778") || strings.Contains(unit, "StateDirectory") {
		t.Fatal(unit)
	}
	// with backups: the token from a root-only file, never in the unit itself
	unit := Unit("/usr/local/bin/uniq-core", DefaultListen, u, true)
	if !strings.Contains(unit, "EnvironmentFile=/etc/uniq-relay.env\nStateDirectory=uniq-relay\n") || strings.Contains(unit, "backup-token") {
		t.Fatal(unit)
	}
}
