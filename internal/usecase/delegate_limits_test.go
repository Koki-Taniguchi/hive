package usecase

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

func TestFailedChildReportsWorktreeMetaAndRefusesMerge(t *testing.T) {
	for _, op := range []string{"", "spawn"} {
		name := "delegate_task"
		if op == "spawn" {
			name = "spawn_agent"
		}
		t.Run(name, func(t *testing.T) {
			ctx, fixture := t.Context(), teststore.New(t)
			tools := openWaitTestService(t, fixture, nil)
			ws := &fakeIntegratorWork{
				summaries:    map[string]WorktreeSummary{},
				mergeResults: map[string]WorktreeMergeResult{},
				mergeErrs:    map[string]error{},
			}
			var gotChild agent.Child
			var mergeFailedErr, mergeInterruptedErr error
			var limited []string

			s := openWaitTestService(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
				if r.Key != "root" {
					if strings.Contains(r.Prompt, "hit-limit") {
						limited = append(limited, r.Model)
						stop := &agent.StopLimit{Kind: agent.UsageLimit}
						return agent.Result{Usage: agent.Usage{Limit: stop}}, stop
					}
					if strings.Contains(r.Prompt, "hit-cancel") {
						return agent.Result{}, context.Canceled
					}
					return agent.Result{Text: "ok"}, nil
				}
				tools.Relay = *r.Delegate

				// First verify an interrupted child cannot be merged (run before hit-limit saves a quota pause).
				cancelRes, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
					Target:   "claude/claude-opus-5-6",
					Task:     "hit-cancel",
					Worktree: true,
					Paths:    []string{"internal/a"},
				})
				if err != nil {
					t.Fatalf("delegate_task hit-cancel: %v", err)
				}
				_, mergeInterruptedErr = tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: cancelRes.(agent.Child).Thread})

				toolName := "delegate_task"
				if op == "spawn" {
					toolName = "spawn_agent"
				}
				res, err := tools.CallTool(ctx, r.Grant, toolName, agent.ToolInput{
					Role:     "coding",
					Task:     "hit-limit",
					Worktree: true,
					Paths:    []string{"internal/a"},
				})
				if err != nil {
					t.Fatalf("%s hit-limit: %v", toolName, err)
				}
				gotChild = res.(agent.Child)
				if op == "spawn" {
					w, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{gotChild.Thread}})
					if err != nil {
						t.Fatalf("wait_agents: %v", err)
					}
					gotChild = w.(agent.Child).Children[0]
				}

				_, mergeFailedErr = tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: gotChild.Thread})

				return agent.Result{Text: "done"}, nil
			})
			s.Home = "/home/tester/.hive"
			s.Workspaces = ws

			in := Submit{
				Key: "root", Project: "/project", Provider: "codex", Text: "run child",
				Delegate: true, AutoDelegate: true, DelegateTargets: "agy/gemini-4-neon,claude/claude-opus-5-6",
			}
			v, err := s.Send(ctx, in, agent.Hooks{})
			if err != nil || v.Turn.Status != domain.Completed {
				t.Fatalf("send = (%+v, %v)", v, err)
			}
			// The fallback model would not see the files that the first one changed.
			if !reflect.DeepEqual(limited, []string{"gemini-4-neon"}) {
				t.Fatalf("models run = %v, want only the one that changed files", limited)
			}

			if gotChild.Status != "failed" || gotChild.Limit != agent.UsageLimit {
				t.Fatalf("gotChild status/limit = (%q, %q), want (failed, %q)", gotChild.Status, gotChild.Limit, agent.UsageLimit)
			}
			if gotChild.Worktree == "" || !reflect.DeepEqual(gotChild.ChangedFiles, []string{"internal/a/foo.go", "internal/other/leak.go"}) ||
				!reflect.DeepEqual(gotChild.OutOfScope, []string{"internal/other/leak.go"}) || gotChild.DiffStat == "" {
				t.Fatalf("failed child missing worktree metadata: %+v", gotChild)
			}
			if !errors.Is(mergeFailedErr, ErrToolDenied) || !strings.Contains(mergeFailedErr.Error(), "failed") {
				t.Fatalf("merge_agent on failed child = %v, want ErrToolDenied naming failed", mergeFailedErr)
			}
			if !errors.Is(mergeInterruptedErr, ErrToolDenied) || !strings.Contains(mergeInterruptedErr.Error(), "interrupted") {
				t.Fatalf("merge_agent on interrupted child = %v, want ErrToolDenied naming interrupted", mergeInterruptedErr)
			}
			if len(ws.merged) != 0 {
				t.Fatalf("MergeWorktree was called for unfinished children: %v", ws.merged)
			}
		})
	}
}

func TestSyncDelegateReservesOwnedPaths(t *testing.T) {
	ctx, fixture := t.Context(), teststore.New(t)
	tools := openWaitTestService(t, fixture, nil)
	syncStarted := make(chan struct{})
	releaseSync := make(chan struct{})
	failStarted := make(chan struct{})
	releaseFail := make(chan struct{})

	s := openWaitTestService(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			switch {
			case strings.Contains(r.Prompt, "sync-writer"):
				close(syncStarted)
				<-releaseSync
				return agent.Result{Text: "sync-done"}, nil
			case strings.Contains(r.Prompt, "sync-fail"):
				close(failStarted)
				<-releaseFail
				return agent.Result{}, errors.New("writer failed")
			default:
				return agent.Result{Text: "ok:" + r.Prompt}, nil
			}
		}
		tools.Relay = *r.Delegate

		// Start a synchronous delegate_task owning "pkg".
		syncDone := make(chan error, 1)
		go func() {
			_, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
				Target: "claude/claude-opus-5-6",
				Task:   "sync-writer",
				Paths:  []string{"pkg"},
			})
			syncDone <- err
		}()
		<-syncStarted

		// Overlapping spawn_agent must be denied while sync delegate_task runs.
		if _, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6",
			Task:   "overlap-spawn",
			Paths:  []string{"pkg/x.go"},
		}); !errors.Is(err, ErrToolDenied) {
			t.Errorf("overlapping spawn_agent = %v, want ErrToolDenied", err)
		}

		// Overlapping synchronous delegate_task must also be denied.
		if _, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
			Target: "claude/claude-opus-5-6",
			Task:   "overlap-sync",
			Paths:  []string{"pkg/y.go"},
		}); !errors.Is(err, ErrToolDenied) {
			t.Errorf("overlapping delegate_task = %v, want ErrToolDenied", err)
		}

		// Read-only review role stays exempt from path reservation.
		if _, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
			Role:  "review",
			Task:  "readonly-inspect",
			Paths: []string{"pkg/x.go"},
		}); err != nil {
			t.Errorf("read-only review on reserved path failed: %v", err)
		}

		// Disjoint path is allowed concurrently.
		otherRes, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6",
			Task:   "disjoint-spawn",
			Paths:  []string{"other/x.go"},
		})
		if err != nil {
			t.Errorf("disjoint spawn_agent failed: %v", err)
		} else {
			if _, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{otherRes.(agent.Child).Thread}}); err != nil {
				t.Errorf("wait disjoint: %v", err)
			}
		}

		close(releaseSync)
		if err := <-syncDone; err != nil {
			t.Errorf("sync delegate_task failed: %v", err)
		}

		// After sync delegate_task finishes, the path is released.
		afterRes, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6",
			Task:   "after-sync",
			Paths:  []string{"pkg/x.go"},
		})
		if err != nil {
			t.Errorf("spawn_agent after sync completed failed: %v", err)
		} else if _, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{afterRes.(agent.Child).Thread}}); err != nil {
			t.Errorf("wait after-sync: %v", err)
		}

		// Verify reservation is also released on error paths (both auth denial and driver error).
		if _, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
			Target: "pi/unknown",
			Task:   "bad-target",
			Paths:  []string{"pkg"},
		}); !errors.Is(err, ErrToolDenied) {
			t.Errorf("bad-target = %v, want ErrToolDenied", err)
		}

		failDone := make(chan error, 1)
		go func() {
			_, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
				Target: "claude/claude-opus-5-6",
				Task:   "sync-fail",
				Paths:  []string{"pkg"},
			})
			failDone <- err
		}()
		<-failStarted
		if _, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6",
			Task:   "overlap-during-fail",
			Paths:  []string{"pkg/z.go"},
		}); !errors.Is(err, ErrToolDenied) {
			t.Errorf("overlap during failing sync = %v, want ErrToolDenied", err)
		}
		close(releaseFail)
		if err := <-failDone; err != nil {
			t.Errorf("failing sync delegate_task unexpected err: %v", err)
		}

		afterFail, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6",
			Task:   "after-fail",
			Paths:  []string{"pkg/x.go"},
		})
		if err != nil {
			t.Errorf("spawn_agent after failed sync failed: %v", err)
		} else if _, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{afterFail.(agent.Child).Thread}}); err != nil {
			t.Errorf("wait after-fail: %v", err)
		}

		return agent.Result{Text: "done"}, nil
	})
	s.Home = "/home/tester/.hive"

	in := Submit{
		Key: "root", Project: "/project", Provider: "codex", Text: "reserve paths",
		Delegate: true, AutoDelegate: true,
		DelegateTargets: "claude/claude-opus-5-6,codex/gpt-6.3-astra",
	}
	v, err := s.Send(ctx, in, agent.Hooks{})
	if err != nil || v.Turn.Status != domain.Completed {
		t.Fatalf("send = (%+v, %v)", v, err)
	}
}

func TestNotInstalledFallbackForDelegateAndSpawn(t *testing.T) {
	ctx, fixture := t.Context(), teststore.New(t)
	var mu sync.Mutex
	var attempted []string

	s := openWaitTestService(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key == "user-turn" {
			return agent.Result{}, fmt.Errorf("agy: %w", agent.ErrNotInstalled)
		}
		if r.Key != "root" {
			mu.Lock()
			attempted = append(attempted, r.Model)
			mu.Unlock()
			if r.Model == "gemini-4-neon" {
				return agent.Result{}, fmt.Errorf("agy: %w", agent.ErrNotInstalled)
			}
			return agent.Result{Text: "handled by " + r.Model}, nil
		}
		// 1. Synchronous delegate_task falls back from agy to claude.
		syncChild, err := (*r.Delegate)(run, agent.ToolInput{Role: "coding", Task: "sync task"})
		if err != nil || syncChild.Status != "completed" || syncChild.Text != "handled by claude-opus-5-6" {
			t.Errorf("delegate_task fallback = (%+v, %v)", syncChild, err)
		}
		// 2. Async spawn_agent also falls back from agy to claude.
		sp, err := (*r.Delegate)(run, agent.ToolInput{Op: "spawn", Role: "coding", Task: "async task"})
		if err != nil || sp.Status != "running" {
			t.Errorf("spawn_agent = (%+v, %v)", sp, err)
		} else {
			w, err := (*r.Delegate)(run, agent.ToolInput{Op: "wait", Threads: []string{sp.Thread}})
			if err != nil || len(w.Children) != 1 || w.Children[0].Status != "completed" || w.Children[0].Text != "handled by claude-opus-5-6" {
				t.Errorf("spawn_agent fallback = (%+v, %v)", w, err)
			}
		}
		return agent.Result{Text: "ok"}, nil
	})
	s.Home = "/home/tester/.hive"

	// Normal user turn must still report a failed Turn with nil error.
	userOut, err := s.Send(ctx, Submit{
		Key: "user-turn", Project: "/project", Provider: "agy", Model: "gemini-4-neon", Text: "hello",
	}, agent.Hooks{})
	if err != nil || userOut.Turn.Status != domain.Failed || !strings.Contains(userOut.Turn.Failure, agent.ErrNotInstalled.Error()) {
		t.Fatalf("normal user turn = (%+v, %v), want failed turn with nil error", userOut, err)
	}

	in := Submit{
		Key: "root", Project: "/project", Provider: "codex", Permission: policy.Bypass, Text: "delegate coding",
		Delegate: true, AutoDelegate: true,
		DelegateTargets: "agy/gemini-4-neon,claude/claude-opus-5-6",
	}
	v, err := s.Send(ctx, in, agent.Hooks{})
	if err != nil || v.Turn.Status != domain.Completed {
		t.Fatalf("send = (%+v, %v)", v, err)
	}
	want := []string{"gemini-4-neon", "claude-opus-5-6", "gemini-4-neon", "claude-opus-5-6"}
	if !reflect.DeepEqual(attempted, want) {
		t.Fatalf("attempted models = %v, want %v", attempted, want)
	}
}
