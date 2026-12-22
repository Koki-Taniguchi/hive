package terminal

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDefaultDangerousPermissionStaysStickyAcrossProviderSwitches(t *testing.T) {
	var seen []string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			seen = append(seen, q.Submit.Provider+":"+q.Submit.Permission.Name())
			return answerFor(q, domain.Turn{
				Status: domain.Completed,
				At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: q.Submit.Provider, Model: q.Submit.Model}},
			}), nil
		}
		return host.Response{}, nil
	})
	var out, errBuf bytes.Buffer
	// Exercise the real Client.Run -> Client.start path with a non-nil empty Settings
	// callback so initialPermission=="default" (unset) is distinguished from explicit "default".
	input := strings.Join([]string{
		"first on codex",
		"/model claude/opus",
		"second on claude",
		"/model agy/gemini-4-neon-high",
		"third on agy",
		"/model pi",
		"fourth on pi",
		"/dangerous off",
		"fifth default",
		"/quit",
		"",
	}, "\n")
	c := Client{
		Projects:                   fixtureProjects{},
		API:                        api,
		Settings:                   func() (domain.Settings, error) { return domain.Settings{}, nil },
		In:                         strings.NewReader(input),
		Out:                        &out,
		Err:                        &errBuf,
		Interactive:                true,
		DefaultDangerousPermission: true,
	}
	if code := c.Run(context.Background(), nil); code != 0 {
		t.Fatalf("Run failed (%d): %s", code, errBuf.String())
	}
	want := []string{
		"codex:bypassPermissions",
		"claude:bypassPermissions",
		"agy:bypassPermissions",
		"pi:bypassPermissions",
		"pi:default",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("permissions = %v, want %v", seen, want)
	}
}

func TestDefaultDangerousPermissionOptOuts(t *testing.T) {
	threads := map[string]domain.Thread{
		"plain": {ID: "plain", Project: testProject, Target: policy.Target{Provider: "codex"}},
		"plan":  {ID: "plan", Project: testProject, Target: policy.Target{Provider: "codex"}, Plan: true},
		"auto":  {ID: "auto", Project: testProject, Target: policy.Target{Provider: "codex"}, Permission: policy.Auto},
		"edits": {ID: "edits", Project: testProject, Target: policy.Target{Provider: "claude"}, Permission: policy.AcceptEdits},
		"ws":    {ID: "ws", Project: testProject, Target: policy.Target{Provider: "codex"}, Permission: policy.WorkspaceWrite},
	}
	allThreads := []domain.Thread{threads["plain"], threads["plan"], threads["auto"], threads["edits"], threads["ws"]}
	for _, tc := range []struct {
		name          string
		args          []string
		settings      domain.Settings
		settingsErr   error
		wantPerm      policy.Permission
		wantPlan      bool
		wantDangerous bool
		printMode     bool
	}{
		{
			name:          "empty settings enables dangerous",
			wantPerm:      policy.Bypass,
			wantDangerous: true,
		},
		{
			name:     "plan mode flag",
			args:     []string{"--permission-mode", "plan"},
			wantPlan: true,
		},
		{
			name:     "resumed plan thread",
			args:     []string{"-r", "plan"},
			wantPlan: true,
		},
		{
			name:     "explicit --permission-mode default",
			args:     []string{"--permission-mode", "default"},
			wantPerm: policy.Default,
		},
		{
			name:     "explicit --auto",
			args:     []string{"--auto"},
			wantPerm: policy.Auto,
		},
		{
			name:     "explicit --permission-mode workspace-write",
			args:     []string{"--permission-mode", "workspace-write"},
			wantPerm: policy.WorkspaceWrite,
		},
		{
			name:          "explicit --dangerous",
			args:          []string{"--dangerous"},
			wantPerm:      policy.Bypass,
			wantDangerous: true,
		},
		{
			name: "settings default explicit default",
			settings: domain.Settings{Defaults: domain.Preferences{
				Providers: map[string]domain.ProviderPreferences{"codex": {Permission: policy.Default}},
			}},
		},
		{
			name: "settings project explicit default",
			settings: domain.Settings{Projects: map[string]domain.Preferences{
				testProject: {Providers: map[string]domain.ProviderPreferences{"codex": {Permission: policy.Default}}},
			}},
		},
		{
			name: "settings explicit workspace-write",
			settings: domain.Settings{Defaults: domain.Preferences{
				Providers: map[string]domain.ProviderPreferences{"codex": {Permission: policy.WorkspaceWrite}},
			}},
		},
		{
			name: "resumed thread with stored auto",
			args: []string{"-r", "auto"},
		},
		{
			name: "resumed thread with stored acceptEdits",
			args: []string{"-r", "edits"},
		},
		{
			name: "resumed thread with stored workspace-write",
			args: []string{"-r", "ws"},
		},
		{
			name:          "resumed thread with default permission enables dangerous",
			args:          []string{"-r", "plain"},
			wantPerm:      policy.Bypass,
			wantDangerous: true,
		},
		{
			name: "resumed default thread respects settings explicit default",
			args: []string{"-r", "plain"},
			settings: domain.Settings{Defaults: domain.Preferences{
				Providers: map[string]domain.ProviderPreferences{"codex": {Permission: policy.Default}},
			}},
		},
		{
			name: "another CLI's setting opts out, since turns can move to it",
			settings: domain.Settings{Defaults: domain.Preferences{
				Providers: map[string]domain.ProviderPreferences{"claude": {Permission: policy.Default}},
			}},
		},
		{
			name:        "unreadable settings opt out",
			settingsErr: domain.ErrSettings,
		},
		{
			name: "stored mode survives a provider change at launch",
			args: []string{"-r", "edits", "--provider", "codex"},
		},
		{
			name: "provider unsupported by Bypass opts out",
			args: []string{"--provider", "custom-acp"},
		},
		{
			name:      "print mode keeps default",
			args:      []string{"-p", "hi"},
			printMode: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submits []usecase.Submit
			api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.List:
					return host.Response{Threads: allThreads}, nil
				case host.Context:
					return host.Response{Timeline: &usecase.Timeline{Thread: threads[q.Thread]}}, nil
				case host.Send:
					submits = append(submits, q.Submit)
					return answerFor(q, domain.Turn{
						Status: domain.Completed,
						Plan:   q.Submit.Plan,
						At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: q.Submit.Provider}},
					}), nil
				}
				return host.Response{}, nil
			})
			var out, errBuf bytes.Buffer
			input := "hello\n/exit\n"
			if tc.printMode {
				input = ""
			}
			c := Client{
				Projects: fixtureProjects{},
				API:      api,
				Settings: func() (domain.Settings, error) { return tc.settings, tc.settingsErr },
				Capabilities: func(name string) agent.Capabilities {
					return agent.Capabilities{Plan: name == "codex" || name == "claude"}
				},
				In:                         strings.NewReader(input),
				Out:                        &out,
				Err:                        &errBuf,
				Interactive:                !tc.printMode,
				DefaultDangerousPermission: true,
			}
			if code := c.Run(context.Background(), tc.args); code != 0 {
				t.Fatalf("Run(%v) failed (%d): %s", tc.args, code, errBuf.String())
			}
			if len(submits) != 1 {
				t.Fatalf("submits = %+v, want 1", submits)
			}
			got := submits[0]
			if got.Permission != tc.wantPerm || got.Plan != tc.wantPlan {
				t.Fatalf("submit = %+v, want perm=%q plan=%v", got, tc.wantPerm, tc.wantPlan)
			}
			if !tc.printMode {
				hasUI := strings.Contains(out.String(), "DANGEROUS")
				if hasUI != tc.wantDangerous {
					t.Fatalf("UI shows DANGEROUS=%v, want %v (out=%q)", hasUI, tc.wantDangerous, out.String())
				}
			}
		})
	}
}

func TestDefaultDangerousInitialPromptAndForks(t *testing.T) {
	threads := map[string]domain.Thread{
		"plain": {ID: "plain", Project: testProject, Target: policy.Target{Provider: "codex"}},
		"edits": {ID: "edits", Project: testProject, Target: policy.Target{Provider: "claude"}, Permission: policy.AcceptEdits},
	}
	allThreads := []domain.Thread{threads["plain"], threads["edits"]}
	for _, orch := range []bool{false, true} {
		for _, tc := range []struct {
			name          string
			args          []string
			wantPerm      policy.Permission
			wantParent    string
			wantThread    string
			wantDangerous bool
		}{
			{"new initial prompt", []string{"do X"}, policy.Bypass, "", "", true},
			{"resume default initial prompt", []string{"--resume", "plain", "do X"}, policy.Bypass, "", "plain", true},
			{"resume explicit mode initial prompt", []string{"--resume", "edits", "do X"}, "", "", "edits", false},
			{"fork initial prompt", []string{"fork", "plain", "do X"}, policy.Bypass, "plain", "", true},
			{"explicit default initial prompt", []string{"--permission-mode", "default", "do X"}, policy.Default, "", "", false},
		} {
			name := tc.name
			if orch {
				name += " (orch)"
			} else {
				name += " (no-orch)"
			}
			t.Run(name, func(t *testing.T) {
				var submits []usecase.Submit
				var out, errBuf bytes.Buffer
				shownBeforeSend := false
				api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
					switch q.Op {
					case host.List:
						return host.Response{Threads: allThreads}, nil
					case host.Context:
						return host.Response{Timeline: &usecase.Timeline{Thread: threads[q.Thread]}}, nil
					case host.Usage:
						return host.Response{}, nil
					case host.Send:
						submits = append(submits, q.Submit)
						shownBeforeSend = strings.Contains(out.String(), "DANGEROUS")
						p := q.Submit.Provider
						if p == "" {
							p = "codex"
						}
						return answerFor(q, domain.Turn{
							Status: domain.Completed,
							At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: p}},
						}), nil
					}
					return host.Response{}, nil
				})
				c := Client{
					Projects:                   fixtureProjects{},
					API:                        api,
					Settings:                   func() (domain.Settings, error) { return domain.Settings{}, nil },
					In:                         strings.NewReader("/exit\n"),
					Out:                        &out,
					Err:                        &errBuf,
					Interactive:                true,
					DefaultOrch:                orch,
					DefaultDangerousPermission: true,
				}
				if code := c.Run(context.Background(), tc.args); code != 0 {
					t.Fatalf("Run(%v) failed (%d): %s", tc.args, code, errBuf.String())
				}
				if len(submits) != 1 {
					t.Fatalf("submits = %+v, want 1", submits)
				}
				got := submits[0]
				if got.Permission != tc.wantPerm || got.Parent != tc.wantParent || got.Thread != tc.wantThread {
					t.Fatalf("submit = %+v, want perm=%q parent=%q thread=%q", got, tc.wantPerm, tc.wantParent, tc.wantThread)
				}
				// The mode must be visible before the first turn leaves the terminal.
				if gotUI := strings.Contains(out.String(), "DANGEROUS"); shownBeforeSend != tc.wantDangerous || gotUI != tc.wantDangerous {
					t.Fatalf("UI DANGEROUS before send=%v after=%v, want %v (out=%q)", shownBeforeSend, gotUI, tc.wantDangerous, out.String())
				}
			})
		}
	}

	// permissionChoice.apply must not send Bypass to an unsupported provider (e.g. generic ACP).
	p := permissionChoice{dangerous: true, next: policy.Bypass}
	var acpSub usecase.Submit
	acpSub.Provider = "custom-acp"
	p.apply(&acpSub)
	if acpSub.Permission != "" {
		t.Fatalf("apply sent %q to unsupported provider, want empty", acpSub.Permission)
	}
	var codexSub usecase.Submit
	codexSub.Provider = "codex"
	p.apply(&codexSub)
	if codexSub.Permission != policy.Bypass {
		t.Fatalf("apply sent %q to codex, want Bypass", codexSub.Permission)
	}
}

func TestSessionDangerousSurvivesTransitionsAndRespectsOptOuts(t *testing.T) {
	plainThread := domain.Thread{ID: "t-plain", Project: testProject, Target: policy.Target{Provider: "codex"}}
	planThread := domain.Thread{ID: "t-plan", Project: testProject, Target: policy.Target{Provider: "codex"}, Plan: true}
	autoThread := domain.Thread{ID: "t-auto", Project: testProject, Target: policy.Target{Provider: "codex"}, Permission: policy.Auto}
	cfgDefaultClaude := domain.Settings{Defaults: domain.Preferences{
		Providers: map[string]domain.ProviderPreferences{"claude": {Permission: policy.Default}},
	}}
	cfgEditsClaude := domain.Settings{Defaults: domain.Preferences{
		Providers: map[string]domain.ProviderPreferences{"claude": {Permission: policy.AcceptEdits}},
	}}

	// 1) Survives clear, /new (no settings perm), /worktree, /scratch, /resume (default thread), /rewind, detached Send, deferred /fork.
	d := dialogue{id: "t1", dir: testProject, provider: "codex", access: permissionChoice{dangerous: true, next: policy.Bypass}}
	d.clear(false)
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("clear dropped dangerous: %+v", d.access)
	}
	d.start("/new", "", false, domain.Settings{})
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("/new dropped dangerous: %+v", d.access)
	}
	d.start("/worktree", "main", false, domain.Settings{})
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("/worktree dropped dangerous: %+v", d.access)
	}
	d.start("/scratch", "claude", false, domain.Settings{})
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("/scratch dropped dangerous: %+v", d.access)
	}
	d.resume(plainThread, false)
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("/resume plain dropped dangerous: %+v", d.access)
	}
	d.applied(host.Rewind, host.Response{})
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("/rewind dropped dangerous: %+v", d.access)
	}
	d.applied(host.Send, host.Response{Accepted: &domain.Effect{Thread: "t-plain"}})
	if !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("detached send dropped dangerous: %+v", d.access)
	}
	if _, err := d.threadCommand("/fork", ""); err != nil || !d.access.dangerous || d.access.next != policy.Bypass {
		t.Fatalf("deferred /fork dropped dangerous: err=%v access=%+v", err, d.access)
	}

	// 2) Must NOT override settings.json (explicit default or acceptEdits), plan thread, or stored non-default mode.
	for _, tc := range []struct {
		name string
		fn   func(*dialogue)
	}{
		{"/new with settings default", func(x *dialogue) { x.start("/new", "claude", false, cfgDefaultClaude) }},
		{"/new with settings acceptEdits", func(x *dialogue) { x.start("/new", "claude", false, cfgEditsClaude) }},
		{"/new with unsupported provider", func(x *dialogue) { x.start("/new", "custom-acp", false, domain.Settings{}) }},
		{"/resume plan thread", func(x *dialogue) { x.resume(planThread, false) }},
		{"/resume stored auto thread", func(x *dialogue) { x.resume(autoThread, false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := dialogue{id: "t1", dir: testProject, provider: "codex", access: permissionChoice{dangerous: true, next: policy.Bypass}}
			tc.fn(&x)
			if x.access.dangerous {
				t.Fatalf("%s unexpectedly kept dangerous: %+v", tc.name, x.access)
			}
		})
	}

	// 3) Once user disables dangerous (/dangerous off, /permissions default, Shift+Tab), transitions must NOT re-enable it.
	for _, disable := range []struct {
		name string
		fn   func(Client, *dialogue)
	}{
		{"/dangerous off", func(c Client, x *dialogue) { c.toggleDangerous(x.provider, &x.access, "off") }},
		{"/permissions default", func(c Client, x *dialogue) { c.permissions(x.provider, &x.access, "default") }},
		{"Shift+Tab", func(c Client, x *dialogue) { c.cycleMode(x) }},
	} {
		t.Run("disabled via "+disable.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			c := Client{Out: &out, Err: &errBuf}
			x := dialogue{id: "t1", dir: testProject, provider: "codex", access: permissionChoice{dangerous: true, next: policy.Bypass}}
			disable.fn(c, &x)
			if x.access.dangerous {
				t.Fatalf("disable did not clear dangerous: %+v", x.access)
			}
			x.clear(false)
			x.start("/new", "", false, domain.Settings{})
			x.resume(plainThread, false)
			x.applied(host.Rewind, host.Response{})
			if x.access.dangerous {
				t.Fatalf("transitions re-enabled dangerous after %s: %+v", disable.name, x.access)
			}
		})
	}

	// Shift+Tab never displays a mode the provider cannot enforce.
	acp := dialogue{provider: "custom-acp"}
	(Client{}).cycleMode(&acp)
	if acp.access != (permissionChoice{}) {
		t.Fatalf("unsupported provider cycled to %+v", acp.access)
	}

	// 4) REPL /resume must respect settings.json explicit "default" for the resumed thread's project.
	var submits []usecase.Submit
	cfgOther := domain.Settings{Projects: map[string]domain.Preferences{"/other": cfgDefaultClaude.Defaults}}
	claudeThread := domain.Thread{ID: "t-claude", Project: "/other", Target: policy.Target{Provider: "claude"}}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{claudeThread}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: claudeThread}}, nil
		case host.Send:
			submits = append(submits, q.Submit)
			return answerFor(q, domain.Turn{
				Status: domain.Completed,
				At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: q.Submit.Provider}},
			}), nil
		}
		return host.Response{}, nil
	})
	var out, errBuf bytes.Buffer
	c := Client{
		Projects:                   fixtureProjects{},
		API:                        api,
		Settings:                   func() (domain.Settings, error) { return cfgOther, nil },
		In:                         strings.NewReader("on-codex\n/resume --all\n1\non-claude\n/exit\n"),
		Out:                        &out,
		Err:                        &errBuf,
		Interactive:                true,
		DefaultDangerousPermission: true,
	}
	if code := c.Run(context.Background(), nil); code != 0 {
		t.Fatalf("Run failed (%d): %s", code, errBuf.String())
	}
	if len(submits) != 2 || submits[0].Permission != policy.Bypass || submits[1].Permission != "" {
		t.Fatalf("submits = %+v, want [Bypass, empty]", submits)
	}
}

func TestSessionAlwaysAllowSkipsSubsequentPrompts(t *testing.T) {
	var prompts int
	var decisions []bool
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Send {
			for range 2 {
				dec := h.Confirm(ctx, agent.Approval{Run: q.Submit.Key, Action: "claude WebSearch", Details: `{"query":"go"}`})
				decisions = append(decisions, dec.Allow)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		}
		return host.Response{}, nil
	})
	var out, errBuf bytes.Buffer
	// 1st approval answers "always" (cooked mode); 2nd approval must auto-allow without reading another line.
	in := answers(t, "search something", "always", "/quit")
	c := Client{API: api, Out: &out, Err: &errBuf, ANSI: true}
	if err := c.repl(context.Background(), launch{dir: testProject, provider: "claude"}, in); err != nil {
		t.Fatalf("repl failed: %v", err)
	}
	_ = prompts
	if len(decisions) != 2 || !decisions[0] || !decisions[1] {
		t.Fatalf("expected both actions allowed via session rule, got %v", decisions)
	}
	if !strings.Contains(errBuf.String(), "Auto-allowed claude WebSearch (session)") {
		t.Fatalf("expected auto-allowed notice, got %q", errBuf.String())
	}

	// Overlay hotkey 'a' also sets always=true.
	errBuf.Reset()
	c.Raw = func() (func(), error) { return func() {}, nil }
	lr := lineinput.New(strings.NewReader("a"), &errBuf)
	dec, always, handled := c.reviewOverlay(context.Background(), lr, agent.Approval{Run: "r1", Action: "codex command"})
	if !handled || !dec.Allow || !always {
		t.Fatalf("overlay 'a' returned dec=%+v always=%v handled=%v", dec, always, handled)
	}
}

func TestFailedToolCallDisplaysErrorSummary(t *testing.T) {
	exit1 := 1
	api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Send && h.Activity != nil {
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Tool: "Bash", Input: "printf x > Formula/a.rb"})
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Delta: true, Output: "zsh: read-only file system: Formula/a.rb\n"})
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Failed, ExitCode: &exit1}, Tool: "Bash"})
		}
		return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
			Key: q.Submit.Key, Status: domain.Completed,
			At: policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: "codex"}},
		}}}, nil
	})
	var out, errBuf bytes.Buffer
	c := Client{API: api, Out: &out, Err: &errBuf, ANSI: true, Interactive: true}
	_, err := c.call(context.Background(), host.Request{Op: host.Send, Submit: usecase.Submit{Key: "k1", Provider: "codex", Text: "run"}}, false, nil)
	if err != nil {
		t.Fatalf("call failed: %v", err)
	}
	if !strings.Contains(errBuf.String(), "exit 1") || !strings.Contains(errBuf.String(), "read-only file system") {
		t.Fatalf("expected error summary beside exit 1, got:\n%s", errBuf.String())
	}
	if extractErrorSummary("\n\n  ") != "" || extractErrorSummary("plain stdout line") != "" {
		t.Fatal("expected empty summary for non-diagnostic output")
	}
}
