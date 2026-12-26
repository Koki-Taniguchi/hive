package usecase_test

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDelegateToAnotherCLI(t *testing.T) {
	for _, mode := range []string{"shared", "worktree", "managed", "rejected", "scratch", "fail", "storage"} {
		t.Run(mode, func(t *testing.T) {
			ctx, fixture := t.Context(), newStore(t)
			ws := &testWork{}
			another := open(t, fixture, nil)
			var s *usecase.Service
			var child agent.Child
			var late agent.Delegate
			var calls, asks int
			var childDir string
			var askedIn []string
			task := agent.ToolInput{Target: "claude/opus", Task: "review tests", Worktree: mode == "worktree" || mode == "scratch"}
			s = open(t, fixture, func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				if r.Key != "root" {
					calls++
					childDir = r.Dir
					if r.Delegate != nil || r.Prompt != task.Task || r.Model != "opus" || r.Context != "" || r.Grant.Secret != "" || r.ResumeID != "" {
						t.Fatal("unexpected child access", r)
					}
					if (r.Dir != "/project") != (mode == "managed" || mode == "worktree") {
						t.Fatal(mode, r.Dir)
					}
					if err := another.Organize(ctx, "root", usecase.ThreadChange{Action: "archive"}); err == nil {
						t.Fatal("active parent archived")
					}
					if !h.Ask(r.Key, "read", "docs") || h.Ask("wrong", "read", "x") {
						t.Fatal("approval scope")
					}
					if got := h.Answer(agent.Question{Run: r.Key, Origin: "claude", Text: "check?", Freeform: true}); len(got) != 1 || got[0] != "review" {
						t.Fatal(got)
					}
					if mode == "fail" {
						return agent.Result{}, errors.New("private failure")
					}
					return agent.Result{Text: strings.Repeat("漢", 13000), Session: "native"}, nil
				}
				if r.Delegate == nil || !strings.Contains(r.Instructions, "delegate_task") || r.Grant.Secret == "" {
					t.Fatal("no delegation configured")
				}
				late = *r.Delegate
				h.Write("parent")
				if _, err := another.CallTool(ctx, r.Grant, "delegate_task", task); !errors.Is(err, usecase.ErrToolDenied) {
					t.Fatal(err)
				}
				another.Relay = late
				bad := task
				bad.Target = "pi"
				if _, err := another.CallTool(ctx, r.Grant, "delegate_task", bad); !errors.Is(err, usecase.ErrToolDenied) {
					t.Fatal(err)
				}
				if _, err := late(ctx, bad); !errors.Is(err, usecase.ErrToolDenied) {
					t.Fatal(err)
				}
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				if _, err := late(canceled, task); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				if mode == "storage" {
					prior := s.Threads
					s.Threads = inject(s, "thread", 2).Threads
					defer func() { s.Threads = prior }()
				}
				value, err := another.CallTool(ctx, r.Grant, "delegate_task", task)
				if mode == "rejected" || mode == "scratch" || mode == "storage" {
					if err == nil {
						t.Fatal(mode)
					}
					return agent.Result{}, nil
				}
				if err != nil {
					t.Fatal(err)
				}
				child = value.(agent.Child)
				if child.Thread == "" || child.Status == "failed" && (child.Text != "" || mode != "fail") || child.Status != "failed" && (child.Status != "completed" || !child.Truncated || !utf8.ValidString(child.Text) || len(child.Text) > 32768) {
					t.Fatal(child.Status, len(child.Text))
				}
				if same, err := late(ctx, task); err != nil || !reflect.DeepEqual(same, child) {
					t.Fatal(err)
				}
				return agent.Result{}, nil
			})
			s.Home, s.Workspaces = testHome, ws
			if err := s.SetAutomatic(ctx, "/project", true); err != nil {
				t.Fatal(err)
			}
			in := first("root")
			in.Text, in.Delegate = "ask @opus to review", true
			if mode == "managed" {
				in.Worktree = true
			}
			if mode == "scratch" {
				in.Project, in.Scratch = "", true
			}
			var written string
			v, err := s.Send(ctx, in, agent.Hooks{Text: func(msg string) { written += msg },
				Input: func(q agent.Question) []string {
					if q.Run != "root" || !strings.HasPrefix(q.Origin, "delegate_task claude/opus [child-") || !strings.HasSuffix(q.Origin, " / claude") {
						t.Fatal(q)
					}
					return []string{"review"}
				}, Confirm: func(a agent.Approval) agent.Decision {
					asks++
					askedIn = append(askedIn, a.Dir)
					if a.Run != "root" || !strings.Contains(a.Action, "delegate_task claude/opus [child-") {
						t.Fatal(a)
					}
					return agent.Decision{Allow: mode != "rejected"}
				}})
			if err != nil || v.Turn.Status != domain.Completed || written != "parent" {
				t.Fatal(v, err)
			}
			if _, err := late(ctx, task); !errors.Is(err, usecase.ErrToolDenied) {
				t.Fatal("stale handler", err)
			}
			if child.Thread == "" {
				if calls != 0 || mode != "rejected" && mode != "scratch" && mode != "storage" {
					t.Fatal(calls)
				}
				return
			}
			if asks != 3 || calls != 1 || askedIn[1] != childDir || askedIn[0] == childDir != (mode == "shared" || mode == "fail") {
				t.Fatal(asks, calls, askedIn, childDir)
			}
			line, err := another.Context(ctx, child.Thread)
			if err != nil || line.Thread.Parent != "root" || line.Thread.DelegatedBy != "root" || line.Thread.Target.Provider != "claude" || line.Thread.Prefix != "" || len(line.Turns) != 1 {
				t.Fatal(line.Thread, err)
			}
		})
	}
}

func TestParentCancellationStopsChild(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var childKey string
	s := open(t, newStore(t), func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key == "root" {
			child, err := (*r.Delegate)(run, agent.ToolInput{Target: "codex", Task: "review"})
			if err != nil || child.Status != "interrupted" {
				t.Fatal(child, err)
			}
			return agent.Result{}, nil
		}
		childKey = r.Key
		cancel()
		if run.Err() == nil {
			t.Fatal("child did not stop")
		}
		return agent.Result{}, run.Err()
	})
	in := first("root")
	in.Text, in.Delegate = "please @codex", true
	v, err := s.Send(ctx, in, agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }})
	if err != nil || v.Turn.Status != domain.Interrupted || childKey == "" {
		t.Fatal(v, err)
	}
	for _, id := range []string{"root", childKey} {
		if got := assertContext(t, s, id, id); got.Active != "" {
			t.Fatal(got)
		}
	}
}

func TestAutoDelegatePermissionCapEffortAndParallelFanOut(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	another := open(t, fixture, nil)
	var mu sync.Mutex
	seenEfforts := map[string]policy.Effort{}
	seenPerms := map[string]policy.Permission{}
	started := make(chan string, 4)
	release := make(chan struct{})
	var events []activity.Event

	s := open(t, fixture, func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			mu.Lock()
			seenEfforts[r.Prompt] = r.Effort
			seenPerms[r.Prompt] = r.Permission
			mu.Unlock()
			if r.Prompt == "parallel-a" || r.Prompt == "parallel-b" {
				if h.Activity != nil {
					h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Running}})
					h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Running}, Delta: true, Output: "chunk"})
					h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Read, State: activity.Completed}})
				}
				started <- r.Prompt
				select {
				case <-release:
				case <-run.Done():
					return agent.Result{}, run.Err()
				}
			}
			if r.Prompt == "fail-spawn" {
				return agent.Result{}, errors.New("boom")
			}
			return agent.Result{Text: "done:" + r.Prompt}, nil
		}
		another.Relay = *r.Delegate

		// Invalid spawn/wait calls are rejected before reaching the pool.
		if _, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "pi", Task: "bad"}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal("expected ErrToolDenied for unapproved spawn target", err)
		}
		if _, err := another.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal("expected ErrToolDenied for empty wait", err)
		}
		if _, err := another.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{"unknown"}}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal("expected ErrToolDenied for unknown thread", err)
		}

		// Sync delegate_task with effort and AutoDelegate permission cap:
		// Parent runs in Auto mode on codex -> claude child gets Auto, agy child downgrades to Default ("").
		syncRes, err := another.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
			Target: "claude/opus", Task: "sync-coding " + strings.Repeat("x", 60), Effort: policy.EffortHigh,
		})
		if err != nil || syncRes.(agent.Child).Status != "completed" {
			t.Fatal("sync delegate failed:", syncRes, err)
		}

		// Spawn two children in parallel: claude (supports Auto) and agy (does NOT support Auto -> must cap to Default).
		aRes, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "parallel-a", Effort: policy.EffortHigh})
		if err != nil || aRes.(agent.Child).Status != "running" {
			t.Fatal("spawn a:", aRes, err)
		}
		bRes, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "agy/gemini-4-hydrogen-low", Task: "parallel-b", Effort: policy.EffortLow})
		if err != nil || bRes.(agent.Child).Status != "running" {
			t.Fatal("spawn b:", bRes, err)
		}
		// Idempotent re-spawn while running returns running without consuming another slot.
		dupRes, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "parallel-a", Effort: policy.EffortHigh})
		if err != nil || dupRes.(agent.Child).Thread != aRes.(agent.Child).Thread || dupRes.(agent.Child).Status != "running" {
			t.Fatal("dup spawn:", dupRes, err)
		}
		// Both children must be running simultaneously before release!
		<-started
		<-started
		// Wait with already-canceled call context returns context.Canceled.
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := another.CallTool(cctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{aRes.(agent.Child).Thread}}); !errors.Is(err, context.Canceled) {
			t.Fatal("expected canceled wait:", err)
		}
		close(release)

		waitRes, err := another.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{aRes.(agent.Child).Thread, bRes.(agent.Child).Thread}})
		if err != nil {
			t.Fatal("wait_agents:", err)
		}
		wc := waitRes.(agent.Child)
		if wc.Status != "completed" || len(wc.Children) != 2 || wc.Children[0].Text != "done:parallel-a" || wc.Children[1].Text != "done:parallel-b" {
			t.Fatalf("unexpected wait result: %+v", wc)
		}
		// Re-spawning an already completed task returns its completed result directly.
		again, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "parallel-a", Effort: policy.EffortHigh})
		if err != nil || again.(agent.Child).Status != "completed" {
			t.Fatalf("completed re-spawn = (%+v, %v)", again, err)
		}
		// Spawn a failing child and verify wait returns status="completed" with child failed status.
		fRes, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "agy/gemini-4-hydrogen-low", Task: "fail-spawn"})
		if err != nil {
			t.Fatal("spawn fail:", err)
		}
		wf, err := another.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{fRes.(agent.Child).Thread}})
		if err != nil || len(wf.(agent.Child).Children) != 1 || wf.(agent.Child).Children[0].Status != "failed" {
			t.Fatalf("wait fail = (%+v, %v)", wf, err)
		}
		return agent.Result{Text: "orchestrated"}, nil
	})
	s.Home = testHome

	in := first("root")
	in.Provider = "codex"
	in.Permission = policy.Auto
	in.Delegate = true
	in.AutoDelegate = true
	in.DelegateTargets = "claude/opus,agy/gemini-4-hydrogen-low"
	in.Text = "run parallel specialists"
	var confirms int
	v, err := s.Send(ctx, in, agent.Hooks{
		Confirm: func(agent.Approval) agent.Decision {
			confirms++
			return agent.Decision{Allow: false}
		},
		Activity: func(e activity.Event) {
			events = append(events, e)
		},
	})
	if err != nil || v.Turn.Status != domain.Completed || confirms != 0 {
		t.Fatalf("send = (%+v, %v), confirms=%d", v, err, confirms)
	}
	if seenEfforts["parallel-a"] != policy.EffortHigh || seenEfforts["parallel-b"] != policy.EffortLow {
		t.Fatalf("efforts = %+v", seenEfforts)
	}
	if seenPerms["parallel-a"] != policy.Auto || seenPerms["parallel-b"] != policy.Auto {
		t.Fatalf("SUB-05 permission cap failed: %+v", seenPerms)
	}
	var nested int
	for _, e := range events {
		if e.Parent != 0 && e.Agent != "" {
			nested++
		}
	}
	if len(events) < 12 || nested != 4 {
		t.Fatalf("expected delegate + nested child activity events, got total=%d nested=%d", len(events), nested)
	}
}

func TestSpawnAgentConcurrencyLimitAndParentCleanup(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	another := open(t, fixture, nil)
	started := make(chan string, 8)
	releaseOne := make(chan struct{})
	block := make(chan struct{})
	s := open(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			started <- r.Prompt
			if r.Prompt == "job-a" {
				select {
				case <-releaseOne:
					return agent.Result{Text: "done-a"}, nil
				case <-run.Done():
					return agent.Result{}, run.Err()
				}
			}
			select {
			case <-block:
				return agent.Result{Text: "ok"}, nil
			case <-run.Done():
				return agent.Result{}, run.Err()
			}
		}
		another.Relay = *r.Delegate
		var firstThread string
		for i := range 8 {
			res, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "job-" + string(rune('a'+i))})
			if err != nil {
				t.Fatalf("spawn %d: %v", i, err)
			}
			if i == 0 {
				firstThread = res.(agent.Child).Thread
			}
		}
		// Verify all 8 spawned children actually run concurrently.
		for range 8 {
			<-started
		}
		// 9th concurrent spawn exceeds maxParallelSubagents (8).
		if _, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "job-i"}); !errors.Is(err, usecase.ErrToolDenied) || !refusedFor(err, "8 children are already running") {
			t.Fatalf("expected ErrToolDenied on 9th concurrent spawn, got %v", err)
		}
		// Completing one child frees a slot for a new spawn, while 9th still fails.
		close(releaseOne)
		if _, err := another.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{firstThread}}); err != nil {
			t.Fatalf("wait first child: %v", err)
		}
		if _, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "job-i"}); err != nil {
			t.Fatalf("spawn after slot release: %v", err)
		}
		<-started
		if _, err := another.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "job-j"}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied at full capacity again, got %v", err)
		}
		// Return without waiting; invoke() must cancel and reap all 8 active spawned children cleanly.
		return agent.Result{Text: "parent done"}, nil
	})
	s.Home = testHome
	in := first("root")
	in.Delegate, in.AutoDelegate, in.DelegateTargets = true, true, "claude/opus"
	if v, err := s.Send(ctx, in, agent.Hooks{}); err != nil || v.Turn.Status != domain.Completed {
		t.Fatalf("send = (%+v, %v)", v, err)
	}
}

func TestInterruptedChildRelaysUnterminatedReasoning(t *testing.T) {
	for _, spawn := range []bool{false, true} {
		var mu sync.Mutex
		var got []string
		s := open(t, newStore(t), func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			if r.Key != "root" {
				h.Think("first line\nlast words")
				return agent.Result{}, errors.New("stopped")
			}
			op := ""
			if spawn {
				op = "spawn"
			}
			child, err := (*r.Delegate)(run, agent.ToolInput{Op: op, Target: "codex", Task: "review"})
			if spawn && err == nil {
				_, err = (*r.Delegate)(run, agent.ToolInput{Op: "wait", Threads: []string{child.Thread}})
			}
			return agent.Result{}, err
		})
		in := first("root")
		in.Text, in.Delegate = "please @codex", true
		if _, err := s.Send(t.Context(), in, agent.Hooks{
			Details: true,
			Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} },
			Activity: func(e activity.Event) {
				mu.Lock()
				defer mu.Unlock()
				if e.Tool == "thinking" {
					got = append(got, e.Output)
				} else if e.Item.Kind == activity.Delegate && e.Item.State != activity.Running {
					got = append(got, "end")
				}
			},
		}); err != nil {
			t.Fatal(err)
		}
		if want := []string{"first line", "last words", "end"}; !slices.Equal(got, want) {
			t.Fatalf("spawn=%v got %q, want %q", spawn, got, want)
		}
	}
}

// A parent that waits for an approval must not stop its subagents.
func TestChildFinishesWhileAnApprovalIsOpen(t *testing.T) {
	asked, answer := make(chan struct{}), make(chan struct{})
	var shown []string
	s := open(t, newStore(t), func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			<-asked
			h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Tool: "Bash"})
			h.Think("child thought\n")
			return agent.Result{Text: "child done"}, nil
		}
		child, err := (*r.Delegate)(run, agent.ToolInput{Op: "spawn", Target: "codex", Task: "review"})
		if err != nil {
			return agent.Result{}, err
		}
		decided := make(chan bool)
		go func() { decided <- h.Ask(r.Key, "claude Bash", "rm") }()
		got, err := (*r.Delegate)(run, agent.ToolInput{Op: "wait", Threads: []string{child.Thread}})
		if err != nil || got.Status != "completed" || got.Children[0].Text != "child done" {
			t.Errorf("%+v %v", got, err)
		}
		close(answer)
		if !<-decided {
			t.Error("lost the decision")
		}
		return agent.Result{Text: "done"}, nil
	})
	in := first("root")
	in.Text, in.Delegate = "please @codex", true
	if _, err := s.Send(t.Context(), in, agent.Hooks{
		Details: true,
		Confirm: func(a agent.Approval) agent.Decision {
			if a.Action == "claude Bash" {
				close(asked)
				<-answer
				shown = append(shown, "answered")
			}
			return agent.Decision{Allow: true}
		},
		Activity: func(e activity.Event) { shown = append(shown, cmp.Or(e.Output, e.Tool)) },
	}); err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(shown, "answered"); i < 0 || !slices.Contains(shown[i:], "Bash") || !slices.Contains(shown[i:], "child thought") {
		t.Fatal(shown)
	}
}

func TestRoleDelegationReadOnlyCapAndQuotaFallback(t *testing.T) {
	ctx := t.Context()
	db := newStore(t)
	var mu sync.Mutex
	var calls []agent.Request
	var confirmAvailable []bool
	s := open(t, db, func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			mu.Lock()
			calls = append(calls, r)
			confirmAvailable = append(confirmAvailable, h.Ask(r.Key, "edit", "a.go"))
			mu.Unlock()
			// Simulate quota limit on primary coding model (agy/gemini-4-neon) -> should auto-fallback to claude/opus.
			if r.Model == "gemini-4-neon" {
				return agent.Result{Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}}}, &agent.StopLimit{Kind: agent.UsageLimit}
			}
			return agent.Result{Text: "handled by " + r.Model}, nil
		}
		// 1. Read-only review role under Bypass parent must cap Permission to "" and remove Confirm hook.
		rev, err := (*r.Delegate)(run, agent.ToolInput{Role: "review", Task: "audit diff"})
		if err != nil || rev.Status != "completed" {
			t.Fatalf("review child = (%+v, %v)", rev, err)
		}
		// 2. Coding role with primary quota-limited automatically falls back to claude/claude-opus-5-6.
		cod, err := (*r.Delegate)(run, agent.ToolInput{Role: "coding", Task: "implement feature"})
		if err != nil || cod.Status != "completed" || cod.Text != "handled by claude-opus-5-6" {
			t.Fatalf("coding fallback child = (%+v, %v)", cod, err)
		}
		// 3. Spawned coding role also auto-falls back cleanly.
		sp, err := (*r.Delegate)(run, agent.ToolInput{Op: "spawn", Role: "coding", Task: "parallel feature"})
		if err != nil || sp.Status != "running" {
			t.Fatalf("spawn coding = (%+v, %v)", sp, err)
		}
		w, err := (*r.Delegate)(run, agent.ToolInput{Op: "wait", Threads: []string{sp.Thread}})
		if err != nil || len(w.Children) != 1 || w.Children[0].Text != "handled by claude-opus-5-6" {
			t.Fatalf("wait fallback child = (%+v, %v)", w, err)
		}
		// 4. Invalid / internal helper roles (compactor, planner) are rejected.
		if _, err := (*r.Delegate)(run, agent.ToolInput{Role: "compactor", Task: "bad"}); !errors.Is(err, usecase.ErrToolDenied) || !refusedFor(err, `no role "compactor"`) {
			t.Fatalf("compactor role = %v, want ErrToolDenied", err)
		}
		if _, err := (*r.Delegate)(run, agent.ToolInput{Role: "planner", Task: "bad"}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatalf("planner role = %v, want ErrToolDenied", err)
		}
		if _, err := (*r.Delegate)(run, agent.ToolInput{Op: "spawn", Role: "planner", Target: "codex/gpt-6.3-astra", Task: "bad"}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatalf("spawn planner role = %v, want ErrToolDenied", err)
		}
		return agent.Result{Text: "ok"}, nil
	})
	s.Home = testHome
	in := first("root")
	in.Provider = "codex"
	in.Permission = policy.Bypass
	in.Delegate, in.AutoDelegate = true, true
	in.DelegateTargets = "codex/gpt-6.3-astra,agy/gemini-4-neon,claude/claude-opus-5-6"
	if _, err := s.Send(ctx, in, agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }}); err != nil {
		t.Fatal(err)
	}
	// 4 calls: review (1), coding primary quota-stop (2), coding fallback (3), spawned coding skips cached quota-paused primary and runs fallback directly (4).
	if len(calls) != 4 {
		t.Fatalf("expected 4 child calls (review + coding primary/fallback + spawned fallback skipping cached pause), got %d", len(calls))
	}
	// First call: review child.
	if calls[0].Permission != "" || confirmAvailable[0] || !strings.Contains(calls[0].Instructions, "Role: review (read-only)") {
		t.Fatalf("review child not read-only capped: perm=%q confirm=%v prompt=%q", calls[0].Permission, confirmAvailable[0], calls[0].Instructions)
	}
	// Coding fallback call receives parent Bypass permission and coding role instructions.
	if calls[2].Model != "claude-opus-5-6" || calls[2].Permission != policy.Bypass || !strings.Contains(calls[2].Instructions, "Role: coding") {
		t.Fatalf("coding fallback mismatch: model=%q perm=%q prompt=%q", calls[2].Model, calls[2].Permission, calls[2].Instructions)
	}
	// Spawned coding child skips the quota-paused primary and goes straight to fallback opus.
	if calls[3].Model != "claude-opus-5-6" || calls[3].Permission != policy.Bypass {
		t.Fatalf("spawned coding fallback mismatch: model=%q perm=%q", calls[3].Model, calls[3].Permission)
	}
}

type removingWorkspace struct {
	*testWork
	removed   []string
	untouched bool
	err       error
}

func (w *removingWorkspace) Untouched(context.Context, domain.Thread) (bool, error) {
	return w.untouched, w.err
}

func (w *removingWorkspace) Capture(ctx context.Context, t domain.Thread, run, phase string) (domain.Snapshot, error) {
	return domain.Snapshot{Head: "same-head", Tree: "same-tree"}, nil
}

func (w *removingWorkspace) Remove(_ context.Context, t domain.Thread) error {
	w.removed = append(w.removed, t.ID)
	return nil
}

// Snapshots leave out new and staged files, so equal snapshots alone must not
// delete the worktree.
func TestUnchangedChildWorktreeAutoRemoved(t *testing.T) {
	for name, c := range map[string]struct {
		untouched bool
		err       error
		removed   int
	}{
		"unchanged":     {untouched: true, removed: 1},
		"only new file": {},
		"unknown":       {untouched: true, err: errors.New("git failed")},
	} {
		t.Run(name, func(t *testing.T) {
			ws := &removingWorkspace{testWork: &testWork{}, untouched: c.untouched, err: c.err}
			s := open(t, newStore(t), func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
				if r.Key != "root" {
					return agent.Result{Text: "done"}, nil
				}
				res, err := (*r.Delegate)(run, agent.ToolInput{Target: "claude/opus", Task: "noop", Worktree: true})
				if err != nil || res.Status != "completed" {
					t.Fatalf("child = (%+v, %v)", res, err)
				}
				return agent.Result{Text: "ok"}, nil
			})
			s.Home, s.Workspaces = testHome, ws
			in := first("root")
			in.Delegate, in.AutoDelegate, in.DelegateTargets = true, true, "claude/opus"
			if _, err := s.Send(t.Context(), in, agent.Hooks{}); err != nil {
				t.Fatal(err)
			}
			if len(ws.removed) != c.removed {
				t.Fatalf("removed worktrees = %v, want %d", ws.removed, c.removed)
			}
		})
	}
}

func refusedFor(err error, reason string) bool {
	refusal, ok := errors.AsType[agent.Refusal](err)
	return ok && strings.Contains(string(refusal), reason)
}
