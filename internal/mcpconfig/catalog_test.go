package mcpconfig

import (
	"fmt"
	"testing"
)

func TestCatalogScopeValidationOnLoadAndEdit(t *testing.T) {
	for _, path := range []string{"relative", "/project/..", "/project/", "/p\x00", "/\xff"} {
		c := Catalog{Projects: map[string]map[string]Server{path: {}}}
		if c.Validate() == nil {
			t.Errorf("loaded %q", path)
		}
		var fresh Catalog
		if err := fresh.Set(path, "name", "add", Server{Command: "tool"}); err == nil || fresh.Projects != nil {
			t.Errorf("edited %q", path)
		}
	}
	var c Catalog
	if err := c.Set("/p", "hive", "add", Server{Command: "tool"}); err == nil {
		t.Fatal("reserved name")
	}
}

func TestProjectOverrideRetainsItsTransportWhileDisabled(t *testing.T) {
	var c Catalog
	const id = "e714e68e69fc6a3258d2de8c9ec0b3404fd1b955b95eff7c1381e9ff6a03d351"
	local := Server{Command: "tool", Args: []string{"--serve"}}
	other := Server{URL: "https://example.invalid"}
	if err := c.Set("/p", "demo", "add", local); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("/q", "demo", "add", other); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"disable", "enable"} {
		if err := c.Set("/p", "demo", op, Server{}); err != nil {
			t.Fatal(err)
		}
		own := c.Effective("/p")["demo"]
		if own.Active() != (op == "enable") || own.ID("demo") != id {
			t.Fatal(op, own)
		}
		if got := c.Effective("/q")["demo"]; got.URL != other.URL || !got.Active() {
			t.Fatal(op, got)
		}
		if len(c.Servers) != 0 {
			t.Fatal(c.Servers)
		}
	}
}

func TestReplaceDisableMarkerEvenAtCapacity(t *testing.T) {
	c := Catalog{Servers: map[string]Server{"tool": {Command: "default"}}}
	if err := c.Set("/p", "tool", "disable", Server{}); err != nil {
		t.Fatal(err)
	}
	for i := range 31 {
		if err := c.Set("/p", fmt.Sprint("n", i), "add", Server{Command: "local"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Set("/p", "extra", "add", Server{Command: "local"}); err == nil {
		t.Fatal("added server 33")
	}
	if err := c.Set("/p", "tool", "add", Server{Command: "override"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("/p", "tool", "disable", Server{}); err != nil {
		t.Fatal(err)
	}
	own := c.Effective("/p")
	if len(own) != 32 || own["tool"].Command != "override" || own["tool"].Active() || !c.Servers["tool"].Active() {
		t.Fatal(own)
	}
}

func TestReenablingInheritedEntryFollowsUserChanges(t *testing.T) {
	c := Catalog{Servers: map[string]Server{"tool": {Command: "original"}}}
	if err := c.Set("/p", "tool", "enable", Server{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("/p", "tool", "disable", Server{}); err != nil {
		t.Fatal(err)
	}
	c.Servers["tool"] = Server{Command: "replacement"}
	if c.Effective("/p")["tool"].Active() {
		t.Fatal("mask lost")
	}
	if err := c.Set("/p", "tool", "enable", Server{}); err != nil {
		t.Fatal(err)
	}
	if len(c.Projects["/p"]) != 0 || c.Effective("/p")["tool"].Command != "replacement" {
		t.Fatal(c)
	}
}
