package mcpconfig

import (
	"maps"
	"slices"
	"testing"
)

func TestConnectorChoices(t *testing.T) {
	const drive = "https://drive.example/mcp"
	var c Connectors
	set := func(all, on bool) {
		t.Helper()
		if err := c.Set("/p", all, "claude", drive, ConnectorChoice{Name: "Drive", On: on}); err != nil {
			t.Fatal(err)
		}
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	check := func(here, elsewhere bool) {
		t.Helper()
		if c.Effective("/p", "claude")[drive].On != here || c.Effective("/other", "claude")[drive].On != elsewhere {
			t.Fatalf("%+v", c)
		}
		if len(c.Effective("/p", "codex")) != 0 {
			t.Fatal("another CLI got the connector")
		}
	}
	check(false, false)
	set(false, true)
	check(true, false)
	set(false, false)
	check(false, false)
	set(true, true)
	check(true, true)
	set(false, false)
	check(false, true)
	if names := slices.Collect(maps.Keys(c.Effective("/p", "claude"))); len(names) != 0 {
		t.Fatal(names)
	}
	set(true, true) // drops the exception of this project
	check(true, true)
	set(true, false)
	check(false, false)
}

func TestInvalidConnectors(t *testing.T) {
	for _, v := range [][3]string{
		{"claude", "", "x"}, {"claude", "http://a.example", "x"}, {"claude", "https://*.example", "x"},
		{"codex", "_default", "x"}, {"codex", "a", "x\x1b"}, {"pi", "a", "x"},
	} {
		choice := ConnectorChoice{Name: v[2], On: true}
		var c Connectors
		if c.Set("/p", true, v[0], v[1], choice) == nil {
			t.Error(v)
		}
		bad := ConnectorChoices{v[0]: {v[1]: choice}}
		if (Connectors{User: bad}).Validate() == nil || (Connectors{Projects: map[string]ConnectorChoices{"/p": bad}}).Validate() == nil {
			t.Error(v)
		}
	}
	var c Connectors
	if c.Set("relative", false, "codex", "a", ConnectorChoice{On: true}) == nil || (Connectors{Projects: map[string]ConnectorChoices{"relative": nil}}).Validate() == nil {
		t.Error("relative project")
	}
}
