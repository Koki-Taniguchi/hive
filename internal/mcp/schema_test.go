package mcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func byName(t *testing.T, grant policy.Tools) map[string]schema {
	t.Helper()
	result := map[string]schema{}
	for _, tool := range available(grant) {
		if _, dup := result[tool.Name]; dup || tool.Name == "" || strings.TrimSpace(tool.Description) == "" || tool.Input.Type != "object" || tool.Input.Additional || tool.Input.Properties == nil {
			t.Fatal(tool)
		}
		result[tool.Name] = tool.Input
	}
	return result
}

func TestToolVisibilityForEveryGrant(t *testing.T) {
	// The 5 independent grants do not imply each other.
	for mask := range 32 {
		t.Run(fmt.Sprintf("%05b", mask), func(t *testing.T) {
			p := policy.Tools{Enabled: true, Threads: mask&1 != 0, Project: mask&2 != 0, Global: mask&4 != 0, Write: mask&8 != 0}
			if mask&16 != 0 {
				p.Targets = "claude/opus,pi"
			}
			tools := byName(t, p)
			want := []string{"thread_read"}
			if p.Threads {
				want = append(want, "thread_list")
			}
			if p.Project || p.Global {
				want = append(want, "memory_read", "memory_search")
			}
			if p.Project && p.Write {
				want = append(want, "memory_write")
			}
			if p.Targets != "" {
				want = append(want, "delegate_task", "spawn_agent", "wait_agents")
			}
			slices.Sort(want)
			if got := slices.Sorted(maps.Keys(tools)); !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			_, otherThread := tools["thread_read"].Properties["thread"]
			if otherThread != p.Threads {
				t.Fatal("thread selection leaked across scopes")
			}
		})
	}
}

func TestReadScopesAndDefault(t *testing.T) {
	for _, tc := range []struct {
		p, g   bool
		scopes []string
	}{
		{true, false, []string{"project"}}, {false, true, []string{"global"}}, {true, true, []string{"project", "global"}},
	} {
		tools := byName(t, policy.Tools{Enabled: true, Project: tc.p, Global: tc.g})
		for _, name := range []string{"memory_read", "memory_search"} {
			props := tools[name].Properties
			want := object{"type": "string", "enum": tc.scopes, "default": tc.scopes[0]}
			if !reflect.DeepEqual(props["scope"], want) {
				t.Fatal(name, props, want)
			}
		}
	}
}

func TestPublishedToolArguments(t *testing.T) {
	grant := policy.Tools{Enabled: true, Threads: true, Project: true, Write: true, Targets: "agy,claude/opus"}
	tools := byName(t, grant)
	str := object{"type": "string"}
	scope := object{"type": "string", "default": "project", "enum": []string{"project"}}
	count := object{"type": "integer", "minimum": 0}
	for _, tc := range []struct {
		name       string
		required   []string
		properties map[string]object
	}{
		{"delegate_task", []string{"target", "task"}, map[string]object{
			"target": {"type": "string", "enum": []string{"agy", "claude/opus"}},
			"task":   {"type": "string", "minLength": 1, "maxLength": 16384}, "worktree": {"type": "boolean"},
			"effort": {"type": "string", "enum": []string{"low", "medium", "high", "xhigh", "max"}},
		}},
		{"spawn_agent", []string{"target", "task"}, map[string]object{
			"target": {"type": "string", "enum": []string{"agy", "claude/opus"}},
			"task":   {"type": "string", "minLength": 1, "maxLength": 16384}, "worktree": {"type": "boolean"},
			"effort": {"type": "string", "enum": []string{"low", "medium", "high", "xhigh", "max"}},
		}},
		{"wait_agents", []string{"threads"}, map[string]object{
			"threads": {"type": "array", "items": str, "minItems": 1, "maxItems": 8},
		}},
		{"thread_list", nil, map[string]object{}},
		{"thread_read", nil, map[string]object{
			"thread": str, "request": {"type": "string", "minLength": 1}, "role": {"type": "string", "enum": []string{"user", "assistant"}},
			"offset": count, "byte_offset": count,
		}},
		{"memory_read", []string{"name"}, map[string]object{"name": str, "scope": scope}},
		{"memory_search", nil, map[string]object{"query": str, "scope": scope}},
		{"memory_write", []string{"name", "text", "revision"}, map[string]object{"name": str, "text": str, "revision": count}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tools[tc.name]
			if !slices.Equal(got.Required, tc.required) || len(got.Properties) != len(tc.properties) {
				t.Fatal(got)
			}
			for key, want := range tc.properties {
				prop := maps.Clone(got.Properties[key])
				if tc.name == "thread_read" && slices.Contains([]string{"offset", "byte_offset", "request"}, key) {
					if text, _ := prop["description"].(string); strings.TrimSpace(text) == "" {
						t.Errorf("missing guidance for %s", key)
					}
					delete(prop, "description")
				}
				if !reflect.DeepEqual(prop, want) {
					t.Errorf("%s: got %+v want %+v", key, prop, want)
				}
			}
		})
	}
}

func TestRequiredAndNullableFieldsCannotReachBackend(t *testing.T) {
	tools := available(policy.Tools{Enabled: true, Project: true, Write: true, Targets: "pi"})
	for _, tc := range []struct {
		name string
		args object
	}{
		{"memory_write", object{"name": "n", "revision": 0, "text": "body"}},
		{"memory_read", object{"name": "n"}},
		{"delegate_task", object{"target": "pi", "task": "analyze"}},
		{"spawn_agent", object{"target": "pi", "task": "analyze"}},
		{"wait_agents", object{"threads": []string{"child-1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parse := func(args object) (string, bool) {
				data, err := json.Marshal(object{"name": tc.name, "arguments": args})
				if err != nil {
					t.Fatal(err)
				}
				name, _, ok := parseCall(data, tools)
				return name, ok
			}
			if got, ok := parse(tc.args); !ok || got != tc.name {
				t.Fatal(got)
			}
			for key := range tc.args {
				args := maps.Clone(tc.args)
				delete(args, key)
				if got, ok := parse(args); ok || got != "" {
					t.Errorf("missing %s selected %q", key, got)
				}
				args[key] = nil
				if got, ok := parse(args); ok || got != "" {
					t.Errorf("null %s selected %q", key, got)
				}
			}
		})
	}
}

func TestInvalidCallReturnsNoSelectedTool(t *testing.T) {
	tools := available(policy.Tools{Enabled: true, Global: true, Targets: "pi"})
	for _, data := range []string{
		"[", `{"name":"unknown"}`, `{"name":"memory_search","arguments":null}`, `{"name":"memory_search","arguments":[]}`,
		`{"name":"memory_search","arguments":{"query":null}}`, `{"name":"memory_search","arguments":{"scope":"project"}}`,
		`{"name":"memory_read","arguments":{"name":""}}`, `{"name":"delegate_task","arguments":{"task":"task","target":"codex"}}`,
		`{"name":"delegate_task","arguments":{"task":"task","target":"pi","effort":"bogus"}}`,
		`{"name":"spawn_agent","arguments":{"task":"task","target":"pi","effort":"bogus"}}`,
		`{"name":"wait_agents","arguments":{"threads":[]}}`,
		`{"name":"wait_agents","arguments":{"threads":[""]}}`,
		`{"name":"wait_agents","arguments":{"threads":["a","b","c","d","e","f","g","h","i"]}}`,
		`{"name":"thread_read","arguments":{"role":"user"}}`, `{"name":"thread_read","arguments":{"offset":0,"request":"r","role":"user"}}`,
		`{"name":"thread_read","arguments":{"offset":-1}}`,
	} {
		if name, _, ok := parseCall([]byte(data), tools); ok || name != "" {
			t.Fatalf("invalid call %s selected %q", data, name)
		}
	}
}
