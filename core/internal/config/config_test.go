package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNodesFromFileDoNotInheritExampleFields(t *testing.T) {
	p := filepath.Join(t.TempDir(), "uniq.json")
	os.WriteFile(p, []byte(`{"nodes":[{"name":"pc","host":"10.0.0.5","rpcPorts":[1]},{"name":"box","host":"10.0.0.6","rpcPorts":[1]},{"name":"laptop","host":"10.0.0.7","rpcPorts":[1]}]}`), 0o644)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Node("box").SSH != "" || c.Node("pc").MAC != "" || c.Node("pc").DualBoot {
		t.Fatalf("example values leaked into the user's nodes: %+v", c.Nodes)
	}
	if c.Listen != "127.0.0.1:7777" || c.Big.Profile != "big" {
		t.Fatal("defaults for unset scalars should stay")
	}
}

func TestOpenListenNeedsToken(t *testing.T) {
	p := filepath.Join(t.TempDir(), "uniq.json")
	os.WriteFile(p, []byte(`{"listen":"0.0.0.0:7777"}`), 0o644)
	if _, err := Load(p); err == nil {
		t.Fatal("0.0.0.0 without a token must be refused")
	}
	os.WriteFile(p, []byte(`{"listen":"0.0.0.0:7777","token":"long-random"}`), 0o644)
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltInExtrasFollowNodes(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "uniq.json")
	os.WriteFile(p, []byte(`{"nodes":[{"name":"box","host":"box.local"}],"head":"box",
		"big":{"name":"B","profile":"big","needs":["box"]},"small":{"name":"S","profile":"small","needs":["box"]}}`), 0o644)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Extra) != 0 {
		t.Fatalf("extras that need missing nodes should be left out: %+v", c.Extra)
	}
	d, err := Load(filepath.Join(dir, "none.json"))
	if err != nil || d.Model("gemma") == nil || d.Model("fast") == nil {
		t.Fatalf("defaults keep the extras: %v", err)
	}
}

func TestOldConfigWithoutOptionalGetsTheLaptopDefault(t *testing.T) {
	// the Pi's uniq.json was written before "optional" existed
	p := filepath.Join(t.TempDir(), "uniq.json")
	os.WriteFile(p, []byte(`{"listen":"127.0.0.1:7777","token":"x"}`), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsOptional("laptop") || c.IsOptional("box") {
		t.Fatalf("optional: %v", c.Optional)
	}
	os.WriteFile(p, []byte(`{"listen":"127.0.0.1:7777","token":"x","optional":[]}`), 0o600)
	if c, _ = Load(p); c.IsOptional("laptop") {
		t.Fatal(`"optional": [] must make every node required again`)
	}
}
