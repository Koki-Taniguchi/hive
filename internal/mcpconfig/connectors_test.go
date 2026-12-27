package mcpconfig

import (
	"maps"
	"reflect"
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
		{"codex", "", "x"}, {"codex", "_default", "x"}, {"codex", "a", "x\x1b"}, {"codex", "a\x1b", "x"},
		{"claude", "https://a.example", "x\x1b"}, {"claude", "https://a.example\x1b", "x"}, {"pi", "a", "x"},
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
		valid := map[string]ConnectorChoices{"/p": {"codex": {"a": {}}}}
		if (Connectors{User: bad, Projects: valid}).Validate() == nil {
			t.Error("a valid project hid", v)
		}
	}
	var c Connectors
	if c.Set("relative", false, "codex", "a", ConnectorChoice{On: true}) == nil || (Connectors{Projects: map[string]ConnectorChoices{"relative": nil}}).Validate() == nil {
		t.Error("relative project")
	}
}

func TestConnectorChoicesAreStoredOnlyWhereTheyDiffer(t *testing.T) {
	const drive, mail = "https://drive.example/mcp", "https://mail.example/mcp"
	var c Connectors
	set := func(project string, all bool, provider, id string, v ConnectorChoice, want Connectors) {
		t.Helper()
		if err := c.Set(project, all, provider, id, v); err != nil || !reflect.DeepEqual(c, want) {
			t.Fatalf("%+v, want %+v (%v)", c, want, err)
		}
	}
	on, off := ConnectorChoice{Name: "X", On: true}, ConnectorChoice{Name: "X"}
	renamed := ConnectorChoice{Name: "Y", On: true}
	user := ConnectorChoices{"claude": {drive: on}}
	set("/p", true, "claude", drive, on, Connectors{User: user})
	set("/p", false, "claude", drive, on, Connectors{User: user})
	user = ConnectorChoices{"claude": {drive: renamed}}
	set("/p", true, "claude", drive, renamed, Connectors{User: user})
	user = ConnectorChoices{"claude": {drive: renamed, mail: on}}
	set("/p", true, "claude", mail, on, Connectors{User: user})
	user = ConnectorChoices{"claude": {drive: renamed, mail: on}, "codex": {"a": on}}
	set("/p", true, "codex", "a", on, Connectors{User: user})
	p := ConnectorChoices{"claude": {drive: off}}
	set("/p", false, "claude", drive, off, Connectors{User: user, Projects: map[string]ConnectorChoices{"/p": p}})
	set("/q", false, "claude", drive, off, Connectors{User: user, Projects: map[string]ConnectorChoices{"/p": p, "/q": p}})
	c.Projects = nil
	user = ConnectorChoices{"claude": {mail: on}, "codex": {"a": on}}
	set("/p", true, "claude", drive, off, Connectors{User: user})
}
