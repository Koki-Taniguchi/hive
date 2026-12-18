package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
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
			task := agent.ToolInput{Target: "claude/opus", Task: "review tests", Worktree: mode == "worktree" || mode == "scratch"}
			s = open(t, fixture, func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				if r.Key != "root" {
					calls++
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
				if r.Delegate == nil || !strings.Contains(r.Prompt, "delegate_task") || r.Grant.Secret == "" {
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
				if same, err := late(ctx, task); err != nil || same != child {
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
			if asks != 3 || calls != 1 {
				t.Fatal(asks, calls)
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
