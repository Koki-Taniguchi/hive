package terminal

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestProjectDefaultsInTerminal(t *testing.T) {
	dir := testProject
	off := false
	cfg := domain.Settings{Defaults: domain.Preferences{Provider: "codex", Instructions: "not-for-display", HistoryBudget: 2048, Providers: map[string]domain.ProviderPreferences{"codex": {Model: "base", Permission: policy.WorkspaceWrite}}},
		Projects: map[string]domain.Preferences{dir: {Provider: "claude", Instructions: "also-private", HistoryBudget: 4096, Providers: map[string]domain.ProviderPreferences{"claude": {Model: "opus", Permission: policy.AcceptEdits}, "pi": {Enabled: &off}}}}}
	var submits []usecase.Submit
	var out, log strings.Builder
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Usage {
			return host.Response{}, nil
		}
		if q.Op != host.Send {
			t.Fatal(q)
		}
		s := q.Submit
		submits = append(submits, s)
		return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Project: dir, Target: policy.Target{Provider: s.Provider, Model: s.Model}}}), nil
	})
	c := Client{Projects: fixtureProjects{}, API: api, Settings: func() (domain.Settings, error) { return cfg, nil }, In: strings.NewReader("/status\nhi\n/new codex\nhi2\n/new pi\n/status\n/new claude\n/clear\nhi3\n/scratch claude\n/status\nhi4\n/exit\n"), Out: &out, Err: &log, Interactive: true}
	if code := c.Run(t.Context(), nil); code != 0 || len(submits) != 4 {
		t.Fatal(code, submits, out.String(), log.String())
	}
	for n, want := range []struct {
		p, m        string
		guard, mode policy.Permission
	}{
		{"claude", "opus", policy.AcceptEdits, ""},
		{"codex", "base", policy.WorkspaceWrite, ""},
		{"claude", "opus", policy.Default, policy.Default},
		{"claude", "", "", ""},
	} {
		s := submits[n]
		if s.Provider != want.p || s.Model != want.m || s.ExpectedPermission != want.guard || s.Permission != want.mode || s.HistoryBudget != 0 {
			t.Fatal(n, s)
		}
	}
	for _, want := range []string{"claude/opus acceptEdits", "codex/base workspace-write", "4096 bytes (project settings)", "Instructions    user defaults", "Instructions    project settings", "Provider pi is disabled", "2048 bytes (user defaults)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String(), log.String())
		}
	}
	if strings.Contains(out.String(), "private") || strings.Contains(out.String(), "not-for-display") || strings.Contains(log.String(), "settings.json") {
		t.Fatal(out.String(), log.String())
	}
	c.In = strings.NewReader("/status\n/exit\n")
	cfg.Defaults.Provider = "broken"
	if code := c.Run(t.Context(), []string{"--history-budget", "5678"}); code != 0 || !strings.Contains(out.String(), "5678 bytes (flag)") || !strings.Contains(log.String(), "settings.json") {
		t.Fatal(code, out.String(), log.String())
	}
	log.Reset()
	c.Run(t.Context(), []string{"-p", "hello"})
	if strings.Contains(log.String(), "settings.json") || submits[4].Provider != "codex" || submits[4].ExpectedPermission != policy.Default {
		t.Fatal(log.String(), submits)
	}
}
func TestSettingsStatusShowsOnlyApplicableSources(t *testing.T) {
	cfg := domain.Settings{Defaults: domain.Preferences{Instructions: "private"}, Projects: map[string]domain.Preferences{
		"/p": {Instructions: "project", HistoryBudget: 4096, Providers: map[string]domain.ProviderPreferences{"pi": {Enabled: new(bool)}}},
	}}
	for _, tc := range []struct {
		name    string
		cfg     domain.Settings
		dir     string
		budget  int
		scratch bool
		want    string
	}{
		{"built in", domain.Settings{}, "/p", 0, false, "History budget  16000 bytes (built-in)\n"},
		{"project", cfg, "/p", 0, false, "Provider pi is disabled for this project\nHistory budget  4096 bytes (project settings)\nInstructions    user defaults\nInstructions    project settings\n"},
		{"other", cfg, "/q", 0, false, "History budget  16000 bytes (built-in)\nInstructions    user defaults\n"},
		{"scratch", cfg, "/p", 0, true, "History budget  16000 bytes (built-in)\nInstructions    user defaults\n"},
		{"startup", cfg, "/p", 8192, false, "Provider pi is disabled for this project\nHistory budget  8192 bytes (flag)\nInstructions    user defaults\nInstructions    project settings\n"},
		{"global", domain.Settings{Defaults: domain.Preferences{HistoryBudget: 1234}}, "/p", 0, false, "History budget  1234 bytes (user defaults)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, log strings.Builder
			c := Client{Out: &out, Err: &log, Settings: func() (domain.Settings, error) { return tc.cfg, nil }}
			c.settingsStatus(tc.dir, "pi", tc.budget, tc.scratch)
			if out.String() != tc.want || log.Len() != 0 {
				t.Fatal(out.String(), log.String())
			}
		})
	}
}

func TestPartialSettingsNeverApply(t *testing.T) {
	var out, log strings.Builder
	c := Client{Out: &out, Err: &log, Settings: func() (domain.Settings, error) {
		return domain.Settings{Defaults: domain.Preferences{Provider: "pi"}}, errors.New("private")
	}}
	if v := c.settings(false); !reflect.DeepEqual(v, domain.Settings{}) || log.Len() != 0 {
		t.Fatal(v, log.String())
	}
	c.settingsStatus("/p", "pi", 0, false)
	if log.String() != "Could not load userdata/settings.json; check file format and permissions.\n" || out.String() != "History budget  16000 bytes (built-in)\n" {
		t.Fatal(out.String(), log.String())
	}
}

func TestNewReadsUserSettingsButScratchDefersLookup(t *testing.T) {
	for _, cmd := range []string{"/new", "/worktree", "/scratch"} {
		var out, log strings.Builder
		calls := 0
		c := Client{Out: &out, Err: &log, Settings: func() (domain.Settings, error) { calls++; return domain.Settings{}, errors.New("private") }}
		if err := c.repl(t.Context(), launch{dir: "/p"}, answers(t, cmd, "/exit")); err != nil {
			t.Fatal(err)
		}
		if cmd == "/scratch" {
			if calls != 0 || log.Len() != 0 {
				t.Fatal(cmd, calls, log.String())
			}
		} else if calls != 1 || !strings.Contains(log.String(), "userdata/settings.json") {
			t.Fatal(cmd, calls, log.String())
		}
	}
}

func TestOnlyPendingScratchAcceptsAWorkspace(t *testing.T) {
	v := &usecase.ThreadStatus{Thread: domain.Thread{ID: "t", Project: "/new", Workspace: domain.Workspace{Directory: "/new", Scratch: true}}}
	for _, pending := range []bool{true, false} {
		d := dialogue{id: "t", dir: "/old", scratch: pending}
		before := d
		d.observeWorkspace(nil)
		if d != before {
			t.Fatal(d)
		}
		d.observeWorkspace(v)
		if d.scratch || pending && d.dir != "/new" || !pending && d != before {
			t.Fatal(d)
		}
	}
}
