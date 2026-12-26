package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

// copyWork records in order what happens to the disposable copies.
type copyWork struct {
	fakeIntegratorWork
	base     string
	baseErr  error
	copyErr  error
	from     string
	copied   domain.Thread
	log      []string
	removing func(context.Context)
}

func (w *copyWork) note(s string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.log = append(w.log, s)
}
func (w *copyWork) CopyBase(_ context.Context, dir string) (string, error) {
	return w.base, w.baseErr
}
func (w *copyWork) Copy(_ context.Context, dir string, t domain.Thread) error {
	w.note("copy")
	w.from, w.copied = dir, t
	return w.copyErr
}
func (w *copyWork) Prepare(_ context.Context, t domain.Thread, create bool) error {
	if create && t.ID != "root" {
		w.note("prepare")
	}
	return nil
}
func (w *copyWork) Capture(_ context.Context, _ domain.Thread, _, phase string) (domain.Snapshot, error) {
	w.note(phase)
	return domain.Snapshot{}, nil
}
func (w *copyWork) Untouched(context.Context, domain.Thread) (bool, error) { return true, nil }
func (w *copyWork) Remove(ctx context.Context, t domain.Thread) error {
	w.note("remove")
	if w.removing != nil {
		w.removing(ctx)
	}
	return nil
}

type threadStore = repository.Threads

type childReader struct {
	threadStore
	reader parentReader
}

func (c childReader) Thread(ctx context.Context, r tx.ReadOnlyTx, id string) (domain.Thread, bool, error) {
	return c.reader.Thread(ctx, r, id)
}

type reviewSetup struct {
	service *Service
	work    *copyWork
	parent  domain.Turn
	thread  domain.Thread
	input   agent.ToolInput
	role    domain.RoleSpec
}

func TestOnlyACodexReviewGetsADisposableCopy(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*reviewSetup)
		want bool
	}{
		{"auto", func(*reviewSetup) {}, true},
		{"workspace-write", func(r *reviewSetup) { r.parent.At.Permission = policy.WorkspaceWrite }, true},
		{"bypass", func(r *reviewSetup) { r.parent.At.Permission = policy.Bypass }, true},
		{"linked worktree", func(r *reviewSetup) {
			r.thread.Workspace = domain.Workspace{Directory: "/linked", Branch: "feature"}
		}, true},
		{"requested worktree", func(r *reviewSetup) { r.input.Worktree = true }, true},
		{"default permission", func(r *reviewSetup) { r.parent.At.Permission = policy.Default }, false},
		{"no permission", func(r *reviewSetup) { r.parent.At.Permission = "" }, false},
		{"claude", func(r *reviewSetup) { r.input.Target = "claude/opus" }, false},
		{"agy", func(r *reviewSetup) { r.input.Target = "agy" }, false},
		{"search", func(r *reviewSetup) { r.role.ID = "search" }, false},
		{"writable review", func(r *reviewSetup) { r.role.ReadOnly = false }, false},
		{"no role", func(r *reviewSetup) { r.role = domain.RoleSpec{} }, false},
		{"manual delegation", func(r *reviewSetup) { r.parent.At.Tools.AutoDelegate = false }, false},
		{"scratch", func(r *reviewSetup) {
			r.thread.Workspace = domain.Workspace{Directory: "/scratch", Scratch: true}
		}, false},
		{"no home", func(r *reviewSetup) { r.service.Home = "" }, false},
		{"no workspaces", func(r *reviewSetup) { r.service.Workspaces = nil }, false},
		{"no copier", func(r *reviewSetup) { r.service.Workspaces = &r.work.fakeIntegratorWork }, false},
		{"no remover", func(r *reviewSetup) {
			r.service.Workspaces = struct {
				Workspaces
				WorkspaceCopier
			}{r.work, r.work}
		}, false},
		{"managed policy", func(r *reviewSetup) {
			r.service.CheckRun = func(target policy.Target, mode policy.Permission) error {
				if target != (policy.Target{Provider: "codex", Model: "gpt-6.3-astra"}) || mode != policy.WorkspaceWrite {
					t.Error(target, mode)
				}
				return errors.New("not allowed")
			}
		}, false},
		{"cannot copy", func(r *reviewSetup) { r.work.baseErr = errors.New("not a repository") }, false},
		{"journal", func(r *reviewSetup) {
			r.service.Threads = childReader{reader: parentReader{err: errors.New("read failure")}}
		}, false},
		{"retry of a read-only child", func(r *reviewSetup) {
			r.service.Threads = childReader{reader: parentReader{found: true, parent: domain.Thread{ID: "child"}}}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &reviewSetup{
				service: openWaitTestService(t, teststore.New(t), nil),
				work:    &copyWork{base: "c0ffee"},
				parent: domain.Turn{Key: "run", At: policy.Anchor{Permission: policy.Auto, Tools: policy.Tools{
					Enabled: true, AutoDelegate: true, Targets: "codex/gpt-6.3-astra,claude/opus,agy",
				}}},
				thread: domain.Thread{ID: "parent", Project: "/repo"},
				input:  agent.ToolInput{Target: "codex/gpt-6.3-astra", Task: "review"},
				role:   domain.RoleSpec{ID: "review", ReadOnly: true, Instructions: "Role: review."},
			}
			r.service.Home, r.service.Workspaces = "/home/tester/.hive", r.work
			tc.edit(r)
			want, approval, err := planChildWithRole(r.parent, r.thread, r.input, r.role)
			if err != nil {
				t.Fatal(err)
			}
			hooks := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }}
			got, q, err := r.service.authorizeChild(t.Context(), r.parent, r.thread, hooks, r.input, r.role)
			if err != nil || q != approval {
				t.Fatal(q, err)
			}
			if tc.want {
				note, ok := strings.CutPrefix(got.RoleInstructions, "Role: review.\n\n")
				if !ok || !strings.Contains(note, "disposable copy of "+r.thread.Dir()+",") {
					t.Fatal(got.RoleInstructions)
				}
				want.RoleInstructions = got.RoleInstructions
				want.Worktree, want.Base, want.CopyOf = true, "c0ffee", r.thread.Dir()
				want.Branch = "hive/" + want.Key + "-copy"
				want.Permission, want.ReadOnly = policy.WorkspaceWrite, false
			}
			if got != want {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestClientsCannotAskForACopy(t *testing.T) {
	var c domain.Submission
	if err := json.Unmarshal([]byte(`{"CopyOf":"/etc","copy_of":"/etc","-":"/etc"}`), &c); err != nil || c.CopyOf != "" {
		t.Fatal(c.CopyOf, err)
	}
}

func reviewRoot() Submit {
	return Submit{
		Key: "root", Project: "/project", Provider: "codex", Text: "coordinate", Permission: policy.Bypass,
		Delegate: true, AutoDelegate: true, DelegateTargets: "codex/gpt-6.3-astra,claude/claude-opus-5-6",
	}
}

func TestReviewCopyIsDeletedHoweverTheTurnEnds(t *testing.T) {
	for _, mode := range []string{"success", "failure", "interrupt", "no copy"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := &copyWork{base: "c0ffee"}
			if mode == "no copy" {
				w.copyErr = errors.New("disk full")
			}
			w.removing = func(ctx context.Context) {
				if at, ok := ctx.Deadline(); ctx.Err() != nil || !ok || time.Until(at) > 15*time.Second {
					t.Error("removal needs its own time limit", ctx.Err())
				}
			}
			var child agent.Child
			s := openWaitTestService(t, teststore.New(t), func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				if r.Key != "root" {
					w.note("run")
					if r.Permission != policy.WorkspaceWrite || r.ReadOnly || !r.Disposable || r.Dir != w.copied.Workspace.Directory || !strings.Contains(r.Instructions, "disposable copy of /project,") {
						t.Errorf("%+v", r)
					}
					if h.Ask(r.Key, "write", "/project/a.go") {
						t.Error("an approval reached the user")
					}
					switch mode {
					case "failure":
						return agent.Result{}, errors.New("crashed")
					case "interrupt":
						cancel()
						return agent.Result{}, run.Err()
					}
					return agent.Result{Text: "APPROVE"}, nil
				}
				var err error
				if child, err = (*r.Delegate)(run, agent.ToolInput{Role: "review", Task: "audit"}); err != nil {
					t.Error(err)
				}
				if mode == "success" {
					// The parent has committed since: still the same request.
					w.base = "beef"
					again, err := (*r.Delegate)(run, agent.ToolInput{Role: "review", Task: "audit"})
					if err != nil || !reflect.DeepEqual(again, child) {
						t.Error(again, err)
					}
					if _, err := (*r.Delegate)(run, agent.ToolInput{Op: "merge", Thread: child.Thread, Cleanup: true}); !errors.Is(err, ErrToolDenied) || !strings.Contains(err.Error(), "nothing to merge") {
						t.Error(err)
					}
				}
				return agent.Result{}, nil
			})
			s.Home, s.Workspaces = "/home/tester/.hive", w
			allow := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }}
			if _, err := s.Send(ctx, reviewRoot(), allow); err != nil {
				t.Fatal(err)
			}
			wantLog, wantStatus := []string{"copy", "run", "remove"}, map[string]string{"success": "completed", "interrupt": "interrupted"}[mode]
			if wantStatus == "" {
				wantStatus = "failed"
			}
			if mode == "no copy" {
				wantLog = []string{"copy"} // the adapter cleans up after itself
			}
			if !slices.Equal(w.log, wantLog) || child.Status != wantStatus || len(w.merged) != 0 {
				t.Fatal(w.log, child, w.merged)
			}
			if child.Worktree != "" || child.ChangedFiles != nil || child.DiffStat != "" || child.OutOfScope != nil {
				t.Fatalf("a deleted copy was reported: %+v", child)
			}
			want := domain.Workspace{Directory: "/home/tester/.hive/worktrees/" + child.Thread, Branch: "hive/" + child.Thread + "-copy", Base: "c0ffee"}
			if w.from != "/project" || w.copied.Workspace != want {
				t.Fatal(w.from, w.copied.Workspace)
			}
		})
	}
}

func TestReviewFallbackToClaudeIsReadOnlyAgain(t *testing.T) {
	for _, op := range []string{"", "spawn"} {
		t.Run(op, func(t *testing.T) {
			w := &copyWork{base: "c0ffee"}
			var fallback agent.Request
			s := openWaitTestService(t, teststore.New(t), func(run context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				switch {
				case r.Key == "root":
					child, err := (*r.Delegate)(run, agent.ToolInput{Op: op, Role: "review", Task: "audit"})
					if err == nil && op == "spawn" {
						child, err = (*r.Delegate)(run, agent.ToolInput{Op: "wait", Threads: []string{child.Thread}})
					}
					if err != nil || child.Status != "completed" {
						t.Error(child, err)
					}
				case r.Model == "gpt-6.3-astra":
					if r.Permission != policy.WorkspaceWrite {
						t.Error(r.Permission)
					}
					stop := &agent.StopLimit{Kind: agent.UsageLimit}
					return agent.Result{Usage: agent.Usage{Limit: stop}}, stop
				default:
					fallback = r
					if h.Ask(r.Key, "write", "a.go") {
						t.Error("an approval reached the user")
					}
				}
				return agent.Result{Text: "done"}, nil
			})
			s.Home, s.Workspaces = "/home/tester/.hive", w
			allow := agent.Hooks{Confirm: func(agent.Approval) agent.Decision { return agent.Decision{Allow: true} }}
			if _, err := s.Send(t.Context(), reviewRoot(), allow); err != nil {
				t.Fatal(err)
			}
			if fallback.Model != "claude-opus-5-6" || fallback.Permission != "" || fallback.Dir != "/project" || strings.Contains(fallback.Instructions, "disposable") {
				t.Fatalf("%+v", fallback)
			}
			if !slices.Equal(w.log, []string{"copy", "remove"}) {
				t.Fatal(w.log)
			}
		})
	}
}

func TestCopyNeedsAnAdapterThatCanDeleteIt(t *testing.T) {
	s := openWaitTestService(t, teststore.New(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		t.Error("ran without a copy")
		return agent.Result{}, nil
	})
	s.Home, s.Workspaces = "/home/tester/.hive", &fakeIntegratorWork{}
	v, err := s.Send(t.Context(), Submit{Key: "a", Project: "/project", Provider: "codex", Text: "x", Worktree: true, CopyOf: "/project"}, agent.Hooks{})
	if err != nil || v.Turn.Status != domain.Failed {
		t.Fatal(v, err)
	}
}
