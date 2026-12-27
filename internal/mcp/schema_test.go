package mcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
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
	// The 7 independent grants do not imply each other.
	for mask := range 128 {
		t.Run(fmt.Sprintf("%07b", mask), func(t *testing.T) {
			p := policy.Tools{Enabled: true, Threads: mask&1 != 0, Project: mask&2 != 0, Global: mask&4 != 0, Write: mask&8 != 0, PR: mask&32 != 0}
			if mask&16 != 0 {
				p.Targets = "claude/opus,pi"
			}
			if mask&64 != 0 {
				p.Services = "Drive\nMail"
			}
			tools := byName(t, p)
			want := []string{"thread_read", "update_steps"}
			if p.Services != "" {
				want = append(want, "service_tools", "service_call")
			}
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
				want = append(want, "delegate_task", "spawn_agent", "wait_agents", "merge_agent")
			}
			if p.PR {
				want = append(want, "pr_read")
			}
			if p.PR && p.Write {
				want = append(want, "pr_create", "pr_update", "pr_comment", "pr_merge")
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

func TestExtendedEffortsRequireCodexTarget(t *testing.T) {
	grant := policy.Tools{Enabled: true, Targets: "claude/fable,codex/astra,codex/sol"}
	tools := byName(t, grant)
	for _, name := range []string{"delegate_task", "spawn_agent"} {
		got := tools[name].Properties["effort"]["enum"]
		if !reflect.DeepEqual(got, []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}) {
			t.Fatal(name, got)
		}
	}
}

func TestPublishedToolArguments(t *testing.T) {
	grant := policy.Tools{Enabled: true, Threads: true, Project: true, Write: true, PR: true, Targets: "agy,claude/opus", Services: "Drive\nMail"}
	tools := byName(t, grant)
	services := object{"type": "string", "enum": []string{"Drive", "Mail"}}
	str := object{"type": "string"}
	text := object{"type": "string", "minLength": 1}
	flag := object{"type": "boolean"}
	scope := object{"type": "string", "default": "project", "enum": []string{"project"}}
	count := object{"type": "integer", "minimum": 0}
	for _, tc := range []struct {
		name       string
		required   []string
		properties map[string]object
	}{
		{"delegate_task", []string{"task"}, map[string]object{
			"role":   {"type": "string", "enum": []string{"orchestrator", "coding", "review", "writer", "search", "fast"}},
			"target": {"type": "string", "enum": []string{"agy", "claude/opus"}},
			"task":   {"type": "string", "minLength": 1, "maxLength": 16384}, "worktree": {"type": "boolean"},
			"paths":  {"type": "array", "items": str, "minItems": 1, "maxItems": 16},
			"effort": {"type": "string", "enum": []string{"low", "medium", "high", "xhigh", "max"}},
		}},
		{"spawn_agent", []string{"task"}, map[string]object{
			"role":   {"type": "string", "enum": []string{"orchestrator", "coding", "review", "writer", "search", "fast"}},
			"target": {"type": "string", "enum": []string{"agy", "claude/opus"}},
			"task":   {"type": "string", "minLength": 1, "maxLength": 16384}, "worktree": {"type": "boolean"},
			"paths":  {"type": "array", "items": str, "minItems": 1, "maxItems": 16},
			"effort": {"type": "string", "enum": []string{"low", "medium", "high", "xhigh", "max"}},
		}},
		{"wait_agents", []string{"threads"}, map[string]object{
			"threads": {"type": "array", "items": str, "minItems": 1, "maxItems": 8},
			"mode":    {"type": "string", "enum": []string{"all", "any"}},
		}},
		{"merge_agent", []string{"thread"}, map[string]object{
			"thread":  str,
			"cleanup": {"type": "boolean"},
		}},
		{"thread_list", nil, map[string]object{}},
		{"thread_read", nil, map[string]object{
			"thread": str, "request": {"type": "string", "minLength": 1}, "role": {"type": "string", "enum": []string{"user", "assistant"}},
			"offset": count, "byte_offset": count,
		}},
		{"update_steps", []string{"steps"}, map[string]object{
			"steps": {
				"type":     "array",
				"minItems": 1,
				"maxItems": 12,
				"items": object{
					"type": "object",
					"properties": map[string]object{
						"title":  {"type": "string", "minLength": 1, "maxLength": 160},
						"status": {"type": "string", "enum": []string{"pending", "in_progress", "done", "skipped", "failed"}},
					},
					"required":             []string{"title", "status"},
					"additionalProperties": false,
				},
			},
		}},
		{"memory_read", []string{"name"}, map[string]object{"name": str, "scope": scope}},
		{"memory_search", nil, map[string]object{"query": str, "scope": scope}},
		{"memory_write", []string{"name", "text", "revision"}, map[string]object{
			"name": str, "text": str, "revision": count,
			"replaces": {"type": "array", "items": str, "minItems": 1, "maxItems": 16},
		}},
		{"service_tools", []string{"service"}, map[string]object{"service": services, "query": str, "tool": str}},
		{"service_call", []string{"service", "tool", "arguments"}, map[string]object{"service": services, "tool": text, "arguments": {"type": "object"}}},
		{"pr_read", nil, map[string]object{"url": str}},
		{"pr_create", []string{"title"}, map[string]object{"title": text, "body": str, "base": str, "head": str, "draft": flag}},
		{"pr_update", []string{"url"}, map[string]object{"url": text, "title": str, "body": str, "base": str}},
		{"pr_comment", []string{"url", "body"}, map[string]object{"url": text, "body": text}},
		{"pr_merge", []string{"url", "expected_head_sha"}, map[string]object{
			"url": text, "expected_head_sha": text, "delete_branch": flag,
			"method": {"type": "string", "enum": []string{"squash", "merge", "rebase"}},
		}},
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
	tools := available(policy.Tools{Enabled: true, Project: true, Write: true, PR: true, Targets: "pi", Services: "Drive\nMail"})
	for _, tc := range []struct {
		name string
		args object
	}{
		{"service_tools", object{"service": "Drive"}},
		{"service_call", object{"service": "Mail", "tool": "find", "arguments": object{"q": 1}}},
		{"pr_create", object{"title": "t"}},
		{"pr_update", object{"url": "u", "title": "t"}},
		{"pr_comment", object{"url": "u", "body": "b"}},
		{"pr_merge", object{"url": "u", "expected_head_sha": "abc"}},
		{"memory_write", object{"name": "n", "revision": 0, "text": "body"}},
		{"memory_read", object{"name": "n"}},
		{"delegate_task", object{"target": "pi", "task": "analyze"}},
		{"spawn_agent", object{"target": "pi", "task": "analyze"}},
		{"wait_agents", object{"threads": []string{"child-1"}}},
		{"merge_agent", object{"thread": "child-" + strings.Repeat("0", 32)}},
		{"update_steps", object{"steps": []object{{"title": "Plan", "status": "in_progress"}}}},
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
	tools := available(policy.Tools{Enabled: true, Global: true, Targets: "pi", Services: "Drive", AutoDelegate: true})
	for _, data := range []string{
		"[", `{"name":"unknown"}`, `{"name":"memory_search","arguments":null}`, `{"name":"memory_search","arguments":[]}`,
		`{"name":"memory_search","arguments":{"query":null}}`, `{"name":"memory_search","arguments":{"scope":"project"}}`,
		`{"name":"memory_read","arguments":{"name":""}}`, `{"name":"delegate_task","arguments":{"task":"task","target":"codex"}}`,
		`{"name":"delegate_task","arguments":{"task":"task","target":"pi","effort":"bogus"}}`,
		`{"name":"spawn_agent","arguments":{"task":"task","target":"pi","effort":"bogus"}}`,
		`{"name":"spawn_agent","arguments":{"task":"task","target":"pi","paths":["../escape"]}}`,
		`{"name":"spawn_agent","arguments":{"task":"task","target":"pi","paths":[]}}`,
		`{"name":"delegate_task","arguments":{"task":"task"}}`,
		`{"name":"delegate_task","arguments":{"task":"task","role":"planner"}}`,
		`{"name":"spawn_agent","arguments":{"task":"task","target":"pi","role":"unknown"}}`,
		`{"name":"report_quota","arguments":{"thread":"child-1","kind":"usage_limit"}}`,
		`{"name":"service_tools","arguments":{"service":"drive"}}`,
		`{"name":"service_call","arguments":{"service":"Drive","tool":"x","arguments":[]}}`,
		`{"name":"service_call","arguments":{"service":"Mail","tool":"x","arguments":{}}}`,
		`{"name":"wait_agents","arguments":{"threads":[]}}`,
		`{"name":"wait_agents","arguments":{"threads":[""]}}`,
		`{"name":"wait_agents","arguments":{"threads":["a","b","c","d","e","f","g","h","i"]}}`,
		`{"name":"wait_agents","arguments":{"threads":["child-1"],"mode":"first"}}`,
		`{"name":"merge_agent","arguments":{"thread":""}}`,
		`{"name":"merge_agent","arguments":{"thread":"   "}}`,
		`{"name":"thread_read","arguments":{"role":"user"}}`, `{"name":"thread_read","arguments":{"offset":0,"request":"r","role":"user"}}`,
		`{"name":"thread_read","arguments":{"offset":-1}}`,
		`{"name":"update_steps","arguments":{"steps":[]}}`,
		`{"name":"update_steps","arguments":{"steps":[null]}}`,
		`{"name":"update_steps","arguments":{"steps":[{"title":" ","status":"pending"}]}}`,
		`{"name":"update_steps","arguments":{"steps":[{"title":"ok","status":"running"}]}}`,
		`{"name":"update_steps","arguments":{"steps":[{"title":"` + strings.Repeat("x", 161) + `","status":"pending"}]}}`,
		`{"name":"update_steps","arguments":{"steps":[{"title":"1","status":"pending"},{"title":"2","status":"pending"},{"title":"3","status":"pending"},{"title":"4","status":"pending"},{"title":"5","status":"pending"},{"title":"6","status":"pending"},{"title":"7","status":"pending"},{"title":"8","status":"pending"},{"title":"9","status":"pending"},{"title":"10","status":"pending"},{"title":"11","status":"pending"},{"title":"12","status":"pending"},{"title":"13","status":"pending"}]}}`,
		`{"name":"update_steps","arguments":{"steps":[{"title":"ok","status":"done"}],"extra":true}}`,
	} {
		if name, _, ok := parseCall([]byte(data), tools); ok || name != "" {
			t.Fatalf("invalid call %s selected %q", data, name)
		}
	}
}

func TestPRArgumentsReachBackendIntact(t *testing.T) {
	tools := available(policy.Tools{Enabled: true, Write: true, PR: true})
	for _, tc := range []struct {
		call string
		want agent.ToolInput
	}{
		{`{"name":"pr_read"}`, agent.ToolInput{}},
		{`{"name":"pr_read","arguments":{"url":"https://example.com/o/r/pull/1"}}`, agent.ToolInput{PRURL: "https://example.com/o/r/pull/1"}},
		{`{"name":"pr_create","arguments":{"title":"t","body":"b","base":"main","head":"topic","draft":true}}`, agent.ToolInput{Title: "t", Body: "b", Base: "main", Head: "topic", Draft: true}},
		{`{"name":"pr_update","arguments":{"url":"u","body":""}}`, agent.ToolInput{PRURL: "u"}},
		{`{"name":"pr_update","arguments":{"url":"u","base":"main"}}`, agent.ToolInput{PRURL: "u", Base: "main"}},
		{`{"name":"pr_comment","arguments":{"url":"u","body":"b"}}`, agent.ToolInput{PRURL: "u", Body: "b"}},
		{`{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc"}}`, agent.ToolInput{PRURL: "u", ExpectedHeadSHA: "abc"}},
		{`{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc","method":"rebase","delete_branch":true}}`, agent.ToolInput{PRURL: "u", ExpectedHeadSHA: "abc", Method: "rebase", DeleteBranch: true}},
	} {
		name, got, ok := parseCall([]byte(tc.call), tools)
		if !ok || !strings.HasPrefix(tc.call, `{"name":"`+name+`"`) || !reflect.DeepEqual(got, tc.want) {
			t.Fatal(tc.call, name, got)
		}
	}
}

func TestInvalidPRCallsCannotReachBackend(t *testing.T) {
	tools := available(policy.Tools{Enabled: true, Write: true, PR: true})
	for _, data := range []string{
		`{"name":"pr_read","arguments":{"url":null}}`, `{"name":"pr_read","arguments":{"title":"t"}}`, `{"name":"pr_read","arguments":{"url":1}}`,
		`{"name":"pr_create","arguments":{"title":""}}`, `{"name":"pr_create","arguments":{"title":" "}}`,
		`{"name":"pr_create","arguments":{"title":"t","url":"u"}}`, `{"name":"pr_create","arguments":{"title":"t","draft":"yes"}}`,
		`{"name":"pr_update","arguments":{"url":"u"}}`, `{"name":"pr_update","arguments":{"title":"t"}}`, `{"name":"pr_update","arguments":{"url":"","title":"t"}}`,
		`{"name":"pr_update","arguments":{"url":"u","head":"topic"}}`,
		`{"name":"pr_comment","arguments":{"url":"u","body":""}}`, `{"name":"pr_comment","arguments":{"url":" ","body":"b"}}`,
		`{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":""}}`, `{"name":"pr_merge","arguments":{"url":"","expected_head_sha":"abc"}}`,
		`{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc","method":"fast-forward"}}`,
		`{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc","method":""}}`,
		`{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc","delete_branch":"yes"}}`,
	} {
		if name, _, ok := parseCall([]byte(data), tools); ok || name != "" {
			t.Fatalf("invalid call %s selected %q", data, name)
		}
	}
	// A grant without write access never parses a mutating call.
	read := available(policy.Tools{Enabled: true, PR: true})
	if name, _, ok := parseCall([]byte(`{"name":"pr_comment","arguments":{"url":"u","body":"b"}}`), read); ok || name != "" {
		t.Fatal(name)
	}
}

func TestUpdateStepsArgumentsReachBackendIntact(t *testing.T) {
	tools := available(policy.Tools{Enabled: true})
	name, got, ok := parseCall([]byte(`{"name":"update_steps","arguments":{"steps":[{"title":"Inspect","status":"done"},{"title":"Implement","status":"in_progress"},{"title":"Test","status":"pending"}]}}`), tools)
	if !ok || name != "update_steps" || len(got.Steps) != 3 || got.Steps[0].Title != "Inspect" || got.Steps[0].Status != "done" || got.Steps[1].Status != "in_progress" || got.Steps[2].Status != "pending" {
		t.Fatalf("got (%q, %+v, %v)", name, got, ok)
	}
}

func TestMemoryWriteReplacesValidation(t *testing.T) {
	tools := available(policy.Tools{Enabled: true, Project: true, Write: true})
	name, got, ok := parseCall([]byte(`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":["pref-1","pref-2"]}}`), tools)
	if !ok || name != "memory_write" || got.Name != "topic" || !slices.Equal(got.Replaces, []string{"pref-1", "pref-2"}) {
		t.Fatalf("got (%q, %+v, %v)", name, got, ok)
	}
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("k%d", i)
	}
	tooManyJSON, _ := json.Marshal(tooMany)
	for _, raw := range []string{
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":null}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":[]}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":[""]}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":[" "]}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":[null]}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":["topic"]}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":["dup","dup"]}}`,
		`{"name":"memory_write","arguments":{"name":"topic","text":"merged","revision":2,"replaces":` + string(tooManyJSON) + `}}`,
	} {
		if gotName, _, ok := parseCall([]byte(raw), tools); ok || gotName != "" {
			t.Fatalf("invalid call %s accepted as %q", raw, gotName)
		}
	}
}
