package piinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"uniq/internal/config"
)

func TestWriteConfigKeepsTokenAndLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uniq.json")
	tok, err := WriteConfig(path, filepath.Join(dir, "data"), "/k/key")
	if err != nil || len(tok) < 30 {
		t.Fatalf("token %q err %v", tok, err)
	}
	again, err := WriteConfig(path, filepath.Join(dir, "data"), "/other/key")
	if err != nil || again != tok {
		t.Fatalf("token changed on rerun: %q -> %q (%v)", tok, again, err)
	}
	b, _ := os.ReadFile(path)
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["sshKey"] != "/k/key" || m["listen"] != Listen {
		t.Errorf("config %v", m)
	}
	if _, err := config.Load(path); err != nil {
		t.Errorf("the Pi's config does not load: %v", err)
	}
}

func TestUnitAndAddress(t *testing.T) {
	u := Unit("/var/lib/uniq-core/uniq.json")
	for _, w := range []string{"User=uniq", "serve -config /var/lib/uniq-core/uniq.json", "Restart=always", "UNIQ_DATA="} {
		if !strings.Contains(u, w) {
			t.Errorf("unit lacks %q", w)
		}
	}
	if a := Address("pi.tail1.ts.net", 8443, "abc"); a != "https://pi.tail1.ts.net:8443/#token=abc" {
		t.Error(a)
	}
	if a := Address("pi.tail1.ts.net", 443, "abc"); a != "https://pi.tail1.ts.net/#token=abc" {
		t.Error(a)
	}
}

func TestServesPort(t *testing.T) {
	st := "# Funnel on:\n#     - https://petrus.tail223679.ts.net\n\nhttps://petrus.tail223679.ts.net (Funnel on)\n|-- /       proxy http://127.0.0.1:8080\n\nhttps://petrus.tail223679.ts.net:8443 (Funnel on)\n|-- / proxy http://127.0.0.1:7777\n"
	if !servesPort(st, 8443) {
		t.Error("8443 is served")
	}
	if servesPort(st, 443) {
		t.Error("443 is Starlight's, not Uniq's")
	}
	if servesPort(st, 8444) {
		t.Error("8444 is not served")
	}
}
