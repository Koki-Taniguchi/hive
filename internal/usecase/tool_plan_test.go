package usecase

import (
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestSelectToolsRequiresBothIdentityAndServers(t *testing.T) {
	thread := domain.Thread{Project: "/project", Workspace: domain.Workspace{Directory: "/checkout"}}
	entries := map[string]agent.Upstream{"docs": nil}
	for _, tc := range []struct {
		name     string
		snapshot *agent.Upstreams
		enabled  bool
		warning  string
	}{
		{"missing", nil, false, ""},
		{"empty", &agent.Upstreams{Identity: "v1", Warning: "missing server"}, false, "missing server"},
		{"unnamed", &agent.Upstreams{Servers: entries, Warning: "missing id"}, false, "missing id"},
		{"ready", &agent.Upstreams{Servers: entries, Identity: "v1"}, true, ""},
		{"connectors only", &agent.Upstreams{Connectors: map[string][]agent.Connector{"claude": {{ID: "x"}}}}, false, ""},
		{"partial", &agent.Upstreams{Servers: entries, Identity: "v1", Warning: "skipped one"}, true, "skipped one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got := (Submit{}).selectTools(thread, 0, false, func(project, dir string) *agent.Upstreams {
				calls++
				if project != "/project" || dir != "/checkout" {
					t.Fatal(project, dir)
				}
				return tc.snapshot
			})
			want := toolPlan{warning: tc.warning}
			if tc.snapshot != nil {
				want.connectors = tc.snapshot.Connectors
			}
			if tc.enabled {
				want.access = policy.Tools{Enabled: true, UpstreamID: "v1"}
				want.upstreams = tc.snapshot
			}
			if !reflect.DeepEqual(got, want) || calls != 1 {
				t.Fatal(got, want, calls)
			}
		})
	}
}

func TestTemporaryRunGetsNoTools(t *testing.T) {
	got := Submit{Temporary: true}.selectTools(domain.Thread{}, 5, false, func(string, string) *agent.Upstreams {
		t.Fatal("external tools requested for a temporary run")
		return nil
	})
	if !reflect.DeepEqual(got, (toolPlan{})) {
		t.Fatal(got)
	}
}

func TestSelectToolsCombinesExplicitAndAutomaticGrants(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Submit
		auto uint64
		plan bool
		want policy.Tools
	}{
		{"ordinary", Submit{Text: "@pi", IncludeMemory: true, IncludeGlobal: true}, 0, false, policy.Tools{}},
		{"no_mentions", Submit{Text: "hello", Delegate: true}, 0, false, policy.Tools{}},
		{"mention", Submit{Text: "@pi", Delegate: true}, 0, false, policy.Tools{Enabled: true, Targets: "pi"}},
		{"command", Submit{Text: "!echo @pi", RanShell: true, Delegate: true, DelegateTargets: "claude"}, 0, false, policy.Tools{Enabled: true, Targets: "claude"}},
		{"local", Submit{MCP: true}, 0, false, policy.Tools{Enabled: true}},
		{"explicit", Submit{MCP: true, IncludeMemory: true, WriteMemory: true}, 0, false, policy.Tools{Enabled: true, Project: true, Write: true}},
		{"auto", Submit{}, 5, false, policy.Tools{Enabled: true, Project: true, Write: true, AutoSince: 5}},
		{"auto_reads", Submit{MCP: true, ReadThreads: true, IncludeGlobal: true}, 5, false, policy.Tools{Enabled: true, Project: true, Write: true, AutoSince: 5, Threads: true, Global: true}},
		{"auto_plan", Submit{Text: "@pi", Delegate: true}, 5, true, policy.Tools{Enabled: true, Project: true, AutoSince: 5}},
		{"read_plan", Submit{MCP: true, IncludeGlobal: true, ReadThreads: true}, 0, true, policy.Tools{Enabled: true, Global: true, Threads: true}},
		{"mention_plan", Submit{Text: "@pi", Delegate: true}, 0, true, policy.Tools{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var selectServers agent.SelectUpstreams
			if tc.plan {
				selectServers = func(string, string) *agent.Upstreams { t.Fatal("external tools requested during plan"); return nil }
			}
			got := tc.c.selectTools(domain.Thread{}, tc.auto, tc.plan, selectServers)
			if !reflect.DeepEqual(got, (toolPlan{access: tc.want})) {
				t.Fatal(got, tc.want)
			}
		})
	}
}
