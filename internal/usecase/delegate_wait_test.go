package usecase

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

type waitTestDriver func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (f waitTestDriver) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	return f(ctx, r, h)
}

func (f waitTestDriver) Resolve(p, m string) (agent.Connection, error) {
	return agent.Connection{Target: policy.Target{Provider: p, Model: m, Profile: "profile"}, Resumable: true, Driver: f}, nil
}

func openWaitTestService(t *testing.T, fixture *teststore.Fixture, run waitTestDriver) *Service {
	t.Helper()
	d := fixture.Open(t)
	return &Service{
		Tx: d, Locks: d, Threads: d, Conversation: d, Sessions: d,
		Receipts: d, Outbox: d, Queues: d, Memories: d, Quotas: d,
		Agents: run, Now: func() time.Time { return time.Unix(7, 0) },
	}
}

func TestWaitSubagentsTimeoutPreservesOrderAndAllowsRecollect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		pool := newSubagentPool()
		slow := &spawnedChild{done: make(chan struct{})}
		fast := &spawnedChild{done: make(chan struct{})}
		failed := &spawnedChild{done: make(chan struct{})}
		mid := &spawnedChild{done: make(chan struct{})}
		pool.jobs["slow"] = slow
		pool.jobs["fast"] = fast
		pool.jobs["failed"] = failed
		pool.jobs["mid"] = mid

		go func() {
			time.Sleep(20 * time.Millisecond)
			fast.result = agent.Child{Thread: "fast", Status: "completed", Text: "done-fast"}
			close(fast.done)
		}()
		go func() {
			time.Sleep(25 * time.Millisecond)
			failed.err = errors.New("boom")
			close(failed.done)
		}()
		go func() {
			time.Sleep(60 * time.Millisecond)
			mid.result = agent.Child{Thread: "mid", Status: "completed", Text: "done-mid"}
			close(mid.done)
		}()

		start := time.Now()
		got, err := pool.waitSubagentsFor(ctx, []string{"slow", "fast", "failed", "mid"}, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("first wait failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 50*time.Millisecond {
			t.Fatalf("first wait elapsed = %v, want 50ms", elapsed)
		}
		want := agent.Child{
			Status: "running",
			Children: []agent.Child{
				{Thread: "slow", Status: "running"},
				{Thread: "fast", Status: "completed", Text: "done-fast"},
				{Thread: "failed", Status: "failed"},
				{Thread: "mid", Status: "running"},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("first wait = %+v, want %+v", got, want)
		}

		// Advance past mid completion (t=60ms); second wait should collect mid while slow keeps running.
		time.Sleep(15 * time.Millisecond)
		start = time.Now()
		got, err = pool.waitSubagentsFor(ctx, []string{"mid", "slow"}, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("second wait failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 50*time.Millisecond {
			t.Fatalf("second wait elapsed = %v, want 50ms", elapsed)
		}
		wantSecond := agent.Child{
			Status: "running",
			Children: []agent.Child{
				{Thread: "mid", Status: "completed", Text: "done-mid"},
				{Thread: "slow", Status: "running"},
			},
		}
		if !reflect.DeepEqual(got, wantSecond) {
			t.Fatalf("second wait = %+v, want %+v", got, wantSecond)
		}

		// Finish slow and collect it immediately on the third wait.
		slow.result = agent.Child{Thread: "slow", Status: "completed", Text: "done-slow"}
		close(slow.done)
		start = time.Now()
		got, err = pool.waitSubagentsFor(ctx, []string{"slow"}, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("third wait failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("third wait elapsed = %v, want 0", elapsed)
		}
		wantThird := agent.Child{
			Status:   "completed",
			Children: []agent.Child{{Thread: "slow", Status: "completed", Text: "done-slow"}},
		}
		if !reflect.DeepEqual(got, wantThird) {
			t.Fatalf("third wait = %+v, want %+v", got, wantThird)
		}
	})
}

func TestWaitSubagentsUsesSingleTimerAcrossMultipleJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		pool := newSubagentPool()
		first := &spawnedChild{done: make(chan struct{})}
		second := &spawnedChild{done: make(chan struct{})}
		pool.jobs["first"] = first
		pool.jobs["second"] = second

		go func() {
			time.Sleep(30 * time.Millisecond)
			first.result = agent.Child{Thread: "first", Status: "completed", Text: "one"}
			close(first.done)
		}()
		go func() {
			time.Sleep(60 * time.Millisecond)
			second.result = agent.Child{Thread: "second", Status: "completed", Text: "two"}
			close(second.done)
		}()

		// Single 50ms budget: first finishes at 30ms, second gets only the remaining 20ms.
		start := time.Now()
		got, err := pool.waitSubagentsFor(ctx, []string{"first", "second"}, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("wait failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 50*time.Millisecond {
			t.Fatalf("elapsed = %v, want 50ms (single shared timer)", elapsed)
		}
		want := agent.Child{
			Status: "running",
			Children: []agent.Child{
				{Thread: "first", Status: "completed", Text: "one"},
				{Thread: "second", Status: "running"},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}

		// Once second finishes, re-waiting returns both completed immediately.
		time.Sleep(15 * time.Millisecond)
		start = time.Now()
		got, err = pool.waitSubagentsFor(ctx, []string{"first", "second"}, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("re-wait failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("re-wait elapsed = %v, want 0", elapsed)
		}
		wantDone := agent.Child{
			Status: "completed",
			Children: []agent.Child{
				{Thread: "first", Status: "completed", Text: "one"},
				{Thread: "second", Status: "completed", Text: "two"},
			},
		}
		if !reflect.DeepEqual(got, wantDone) {
			t.Fatalf("re-wait = %+v, want %+v", got, wantDone)
		}
	})
}

func TestWaitSubagentsCancellationValidationAndFastCompatibility(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := newSubagentPool()
		doneOK := &spawnedChild{done: make(chan struct{}), result: agent.Child{Thread: "ok", Status: "completed", Text: "yes"}}
		close(doneOK.done)
		doneLimited := &spawnedChild{done: make(chan struct{}), result: agent.Child{Thread: "limited", Status: "failed", Limit: agent.RateLimit}}
		close(doneLimited.done)
		running := &spawnedChild{done: make(chan struct{})}
		pool.jobs["ok"] = doneOK
		pool.jobs["limited"] = doneLimited
		pool.jobs["running"] = running

		// Unknown thread ID is rejected immediately with ErrToolDenied.
		if _, err := pool.waitSubagentsFor(t.Context(), []string{"ok", "missing"}, 50*time.Millisecond); !errors.Is(err, ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied for unknown thread, got %v", err)
		}

		// Already-canceled context returns context.Canceled even when jobs are complete.
		preCanceled, cancelPre := context.WithCancel(t.Context())
		cancelPre()
		if _, err := pool.waitSubagentsFor(preCanceled, []string{"ok"}, 50*time.Millisecond); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled for pre-canceled ctx, got %v", err)
		}

		// Mid-wait cancellation returns before the wait timeout expires.
		midCtx, cancelMid := context.WithCancel(t.Context())
		go func() {
			time.Sleep(10 * time.Millisecond)
			cancelMid()
		}()
		start := time.Now()
		if _, err := pool.waitSubagentsFor(midCtx, []string{"running"}, 50*time.Millisecond); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on mid-wait cancel, got %v", err)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Millisecond {
			t.Fatalf("cancel elapsed = %v, want 10ms", elapsed)
		}

		// Context deadline matching the wait limit reports DeadlineExceeded rather than running.
		dlCtx, cancelDL := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancelDL()
		if _, err := pool.waitSubagentsFor(dlCtx, []string{"running"}, 50*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}

		// Fast path preserves "partial" status and limit metadata when all jobs finish before timeout.
		got, err := pool.waitSubagentsFor(t.Context(), []string{"ok", "limited"}, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("fast partial wait failed: %v", err)
		}
		want := agent.Child{
			Status: "partial",
			Children: []agent.Child{
				{Thread: "ok", Status: "completed", Text: "yes"},
				{Thread: "limited", Status: "failed", Limit: agent.RateLimit},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fast partial = %+v, want %+v", got, want)
		}
	})
}

func TestWaitAgentsTimeoutViaCallToolAllowsInterleavedToolsAndRecollect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, fixture := t.Context(), teststore.New(t)
		tools := openWaitTestService(t, fixture, nil)
		slowStarted := make(chan struct{})
		releaseSlow := make(chan struct{})
		fastCompleted := make(chan struct{})
		slowCompleted := make(chan struct{})
		extraCompleted := make(chan struct{})

		s := openWaitTestService(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
			if r.Key != "root" {
				if r.Prompt == "slow-task" {
					close(slowStarted)
					select {
					case <-releaseSlow:
						return agent.Result{Text: "done:slow"}, nil
					case <-run.Done():
						return agent.Result{}, run.Err()
					}
				}
				return agent.Result{Text: "done:" + r.Prompt}, nil
			}
			tools.Relay = *r.Delegate

			slowRes, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "slow-task"})
			if err != nil {
				t.Fatalf("spawn slow: %v", err)
			}
			fastRes, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "fast-task"})
			if err != nil {
				t.Fatalf("spawn fast: %v", err)
			}
			slowID := slowRes.(agent.Child).Thread
			fastID := fastRes.(agent.Child).Thread
			<-slowStarted
			<-fastCompleted

			// Permission and ID validation remain intact.
			if _, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{slowID, "unknown"}}); !errors.Is(err, ErrToolDenied) {
				t.Fatalf("expected ErrToolDenied for unknown ID, got %v", err)
			}

			// wait_agents returns after the bounded wait with slow still running and fast completed in requested order.
			firstWait, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{slowID, fastID}})
			if err != nil {
				t.Fatalf("first wait_agents: %v", err)
			}
			got := firstWait.(agent.Child)
			if got.Status != "running" || len(got.Children) != 2 ||
				got.Children[0].Thread != slowID || got.Children[0].Status != "running" ||
				got.Children[1].Thread != fastID || got.Children[1].Status != "completed" || got.Children[1].Text != "done:fast-task" {
				t.Fatalf("first wait_agents = %+v", got)
			}

			// While slow is still running, parent can call update_steps and spawn another subagent.
			if _, err := tools.CallTool(ctx, r.Grant, "update_steps", agent.ToolInput{
				Steps: []activity.Step{{Title: "Waiting for slow worker", Status: activity.StepInProgress}},
			}); err != nil {
				t.Fatalf("update_steps while slow running: %v", err)
			}
			extraRes, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{Target: "claude/opus", Task: "extra-task"})
			if err != nil {
				t.Fatalf("spawn extra while slow running: %v", err)
			}
			extraID := extraRes.(agent.Child).Thread

			// Release slow and collect both remaining workers via a follow-up wait_agents call.
			close(releaseSlow)
			<-slowCompleted
			<-extraCompleted
			secondWait, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{slowID, extraID}})
			if err != nil {
				t.Fatalf("second wait_agents: %v", err)
			}
			done := secondWait.(agent.Child)
			if done.Status != "completed" || len(done.Children) != 2 ||
				done.Children[0].Thread != slowID || done.Children[0].Status != "completed" || done.Children[0].Text != "done:slow" ||
				done.Children[1].Thread != extraID || done.Children[1].Status != "completed" || done.Children[1].Text != "done:extra-task" {
				t.Fatalf("second wait_agents = %+v", done)
			}
			return agent.Result{Text: "done"}, nil
		})
		s.Home = "/home/tester/.hive"

		in := Submit{
			Key: "root", Project: "/project", Provider: "codex", Text: "coordinate",
			Delegate: true, AutoDelegate: true, DelegateTargets: "claude/opus",
		}
		v, err := s.Send(ctx, in, agent.Hooks{
			Activity: func(e activity.Event) {
				if e.Item.Kind != activity.Delegate || e.Item.State != activity.Completed {
					return
				}
				switch {
				case strings.Contains(e.Input, "fast-task"):
					close(fastCompleted)
				case strings.Contains(e.Input, "slow-task"):
					close(slowCompleted)
				case strings.Contains(e.Input, "extra-task"):
					close(extraCompleted)
				}
			},
		})
		if err != nil || v.Turn.Status != domain.Completed {
			t.Fatalf("send = (%+v, %v)", v, err)
		}
	})
}

type fakeIntegratorWork struct {
	mu           sync.Mutex
	summaries    map[string]WorktreeSummary
	mergeResults map[string]WorktreeMergeResult
	mergeErrs    map[string]error
	removed      []string
	merged       []string
	bases        []string // of the compared and merged worktrees
}

func (f *fakeIntegratorWork) Prepare(context.Context, domain.Thread, bool) error { return nil }
func (f *fakeIntegratorWork) Capture(_ context.Context, _ domain.Thread, _, phase string) (domain.Snapshot, error) {
	return domain.Snapshot{Head: "h-" + phase, Tree: "t-" + phase}, nil
}
func (f *fakeIntegratorWork) Inspect(context.Context, domain.Thread, domain.Inspection, domain.Turn) (string, error) {
	return "", nil
}
func (f *fakeIntegratorWork) Restore(context.Context, domain.Thread, domain.Snapshot) error {
	return nil
}
func (f *fakeIntegratorWork) Untouched(context.Context, domain.Thread) (bool, error) {
	return true, nil
}
func (f *fakeIntegratorWork) Remove(_ context.Context, t domain.Thread) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, t.ID)
	return nil
}
func (f *fakeIntegratorWork) SummarizeWorktree(_ context.Context, t domain.Thread) (WorktreeSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bases = append(f.bases, t.Workspace.Base)
	if s, ok := f.summaries[t.ID]; ok {
		return s, nil
	}
	return WorktreeSummary{
		Worktree:     t.Workspace.Directory,
		ChangedFiles: []string{"internal/a/foo.go", "internal/other/leak.go"},
		DiffStat:     "2 files changed, 4 insertions(+)",
	}, nil
}
func (f *fakeIntegratorWork) MergeWorktree(_ context.Context, _ string, t domain.Thread) (WorktreeMergeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.merged = append(f.merged, t.ID)
	f.bases = append(f.bases, t.Workspace.Base)
	if err := f.mergeErrs[t.ID]; err != nil {
		return f.mergeResults[t.ID], err
	}
	if res, ok := f.mergeResults[t.ID]; ok {
		return res, nil
	}
	return WorktreeMergeResult{
		MergedFiles: []string{"internal/a/foo.go"},
		DiffStat:    "1 file changed, 2 insertions(+)",
	}, nil
}

func TestWaitSubagentsModeAnyReturnsOnFirstCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		pool := newSubagentPool()
		slow := &spawnedChild{done: make(chan struct{})}
		fast := &spawnedChild{done: make(chan struct{})}
		pool.jobs["slow"] = slow
		pool.jobs["fast"] = fast

		go func() {
			time.Sleep(15 * time.Millisecond)
			fast.result = agent.Child{Thread: "fast", Status: "completed", Text: "quick"}
			close(fast.done)
			pool.signalDone()
		}()

		start := time.Now()
		got, err := pool.waitSubagentsForMode(ctx, []string{"slow", "fast"}, 200*time.Millisecond, "any")
		if err != nil {
			t.Fatalf("mode=any wait failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 15*time.Millisecond {
			t.Fatalf("mode=any elapsed = %v, want 15ms", elapsed)
		}
		if got.Status != "running" || len(got.Children) != 2 || got.Children[0].Status != "running" || got.Children[1].Status != "completed" {
			t.Fatalf("mode=any got = %+v", got)
		}

		// mode=any timeout when nobody finishes.
		start = time.Now()
		gotTimeout, err := pool.waitSubagentsForMode(ctx, []string{"slow"}, 25*time.Millisecond, "any")
		if err != nil || time.Since(start) != 25*time.Millisecond || gotTimeout.Status != "running" {
			t.Fatalf("mode=any timeout = (%+v, %v, %v)", gotTimeout, err, time.Since(start))
		}

		// mode=any context cancellation.
		cctx, cancel := context.WithCancel(ctx)
		go func() {
			time.Sleep(5 * time.Millisecond)
			cancel()
		}()
		if _, err := pool.waitSubagentsForMode(cctx, []string{"slow"}, 100*time.Millisecond, "any"); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestParallelOwnershipExclusionWorktreeMetaAndMergeAgent(t *testing.T) {
	ctx, fixture := t.Context(), teststore.New(t)
	tools := openWaitTestService(t, fixture, nil)
	ws := &fakeIntegratorWork{
		summaries:    map[string]WorktreeSummary{},
		mergeResults: map[string]WorktreeMergeResult{},
		mergeErrs:    map[string]error{},
	}
	workerAStarted := make(chan struct{})
	releaseA := make(chan struct{})
	finishA := sync.OnceFunc(func() { close(releaseA) })

	var fallbackMergedID string
	s := openWaitTestService(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			if strings.HasSuffix(r.Prompt, "task-a") {
				if !strings.Contains(r.Prompt, "Owned paths (modify only files within these paths): internal/a") {
					t.Errorf("missing owned paths prefix in prompt: %q", r.Prompt)
				}
				close(workerAStarted)
				<-releaseA
				return agent.Result{Text: "done-a"}, nil
			}
			if strings.Contains(r.Prompt, "task-fb") {
				if r.Model == "gemini-4-neon" {
					ws.mu.Lock()
					ws.summaries[r.Key] = WorktreeSummary{} // it stopped before changing anything
					ws.mu.Unlock()
					return agent.Result{Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}}}, &agent.StopLimit{Kind: agent.UsageLimit}
				}
				fallbackMergedID = r.Key
				return agent.Result{Text: "done-fb"}, nil
			}
			return agent.Result{Text: "done-other"}, nil
		}
		tools.Relay = *r.Delegate
		defer finishA() // or a failed check waits for A forever

		// Invalid path rejected.
		if _, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6", Task: "bad-path", Paths: []string{"../escape"},
		}); !errors.Is(err, ErrToolDenied) || !strings.Contains(err.Error(), "inside the project") {
			t.Fatalf("expected ErrToolDenied for invalid paths, got %v", err)
		}

		// Spawn worker A owning internal/a with worktree.
		resA, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6", Task: "task-a", Worktree: true, Paths: []string{"internal/a"},
		})
		if err != nil {
			t.Fatalf("spawn A: %v", err)
		}
		idA := resA.(agent.Child).Thread
		<-workerAStarted

		// Overlapping spawn_agent on internal/a/sub.go is rejected while A is active.
		if _, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6", Task: "overlap-spawn", Worktree: true, Paths: []string{"internal/a/sub.go"},
		}); !errors.Is(err, ErrToolDenied) || !strings.Contains(err.Error(), ownedByAnother) {
			t.Fatalf("expected ErrToolDenied for overlapping spawn_agent, got %v", err)
		}
		// Overlapping sync delegate_task is also rejected while A is active.
		if _, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
			Target: "claude/claude-opus-5-6", Task: "overlap-sync", Worktree: true, Paths: []string{"internal/a/other.go"},
		}); !errors.Is(err, ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied for overlapping delegate_task, got %v", err)
		}
		// Read-only review child on overlapping path IS allowed while A is active.
		if _, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{
			Role: "review", Task: "inspect-a", Paths: []string{"internal/a"},
		}); err != nil {
			t.Fatalf("read-only review on overlapping path failed: %v", err)
		}
		// Disjoint path worker B (non-worktree) IS allowed concurrently.
		resB, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6", Task: "task-b", Worktree: false, Paths: []string{"internal/b"},
		})
		if err != nil {
			t.Fatalf("spawn B: %v", err)
		}
		idB := resB.(agent.Child).Thread

		// merge_agent on still-running child A is denied.
		if _, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: idA}); !errors.Is(err, ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied merging active child, got %v", err)
		}

		// wait_agents mode=any collects B immediately while A is still running.
		anyRes, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{idA, idB}, Mode: "any"})
		if err != nil {
			t.Fatalf("wait mode=any: %v", err)
		}
		anyChild := anyRes.(agent.Child)
		if anyChild.Status != "running" || anyChild.Children[0].Status != "running" || anyChild.Children[1].Status != "completed" {
			t.Fatalf("unexpected mode=any result: %+v", anyChild)
		}

		// merge_agent on non-worktree child B is denied.
		if _, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: idB}); !errors.Is(err, ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied merging non-worktree child, got %v", err)
		}

		// Release A and verify worktree metadata + out_of_scope detection.
		finishA()
		waitA, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{idA}})
		if err != nil {
			t.Fatalf("wait A: %v", err)
		}
		gotA := waitA.(agent.Child).Children[0]
		if gotA.Worktree == "" || len(gotA.ChangedFiles) != 2 || !reflect.DeepEqual(gotA.OutOfScope, []string{"internal/other/leak.go"}) || gotA.DiffStat == "" {
			t.Fatalf("unexpected worktree meta on A: %+v", gotA)
		}

		// After A completes, another worker on internal/a is allowed.
		resA2, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Target: "claude/claude-opus-5-6", Task: "task-a2", Worktree: true, Paths: []string{"internal/a"},
		})
		if err != nil {
			t.Fatalf("re-spawn on internal/a after A finished: %v", err)
		}
		idA2 := resA2.(agent.Child).Thread
		if _, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{idA2}}); err != nil {
			t.Fatalf("wait A2: %v", err)
		}

		// Clean merge of A with cleanup=true removes its worktree.
		mergedA, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: idA, Cleanup: true})
		if err != nil {
			t.Fatalf("merge A: %v", err)
		}
		mA := mergedA.(agent.Child)
		if mA.Status != "merged" || !mA.CleanedUp || !reflect.DeepEqual(mA.MergedFiles, []string{"internal/a/foo.go"}) {
			t.Fatalf("merge A result = %+v", mA)
		}

		// Conflict merge of A2 returns status="conflict" and does NOT remove worktree.
		ws.mu.Lock()
		ws.mergeResults[idA2] = WorktreeMergeResult{Conflicts: []string{"internal/a/foo.go"}, DiffStat: "1 file changed"}
		ws.mergeErrs[idA2] = errors.New("conflict")
		ws.mu.Unlock()
		confRes, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: idA2, Cleanup: true})
		if err != nil {
			t.Fatalf("conflict merge should return structured conflict, got err=%v", err)
		}
		mConf := confRes.(agent.Child)
		if mConf.Status != "conflict" || !reflect.DeepEqual(mConf.Conflicts, []string{"internal/a/foo.go"}) || mConf.CleanedUp {
			t.Fatalf("conflict result = %+v", mConf)
		}

		// Fallback child merge: primary (agy/gemini-4-neon) hits usage limit, fallback (claude/claude-opus-5-6) succeeds;
		// merge_agent with the originally returned thread ID resolves and merges the succeeded fallback thread.
		resFB, err := tools.CallTool(ctx, r.Grant, "spawn_agent", agent.ToolInput{
			Role: "coding", Task: "task-fb", Worktree: true, Paths: []string{"internal/fb"},
		})
		if err != nil {
			t.Fatalf("spawn fb: %v", err)
		}
		idFB := resFB.(agent.Child).Thread
		if _, err := tools.CallTool(ctx, r.Grant, "wait_agents", agent.ToolInput{Threads: []string{idFB}}); err != nil {
			t.Fatalf("wait fb: %v", err)
		}
		mergedFB, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: idFB, Cleanup: true})
		if err != nil || mergedFB.(agent.Child).Status != "merged" {
			t.Fatalf("merge fallback child = (%+v, %v)", mergedFB, err)
		}

		// Invalid merge_agent call (bad ID format).
		if _, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: "not-a-child"}); !errors.Is(err, ErrToolDenied) {
			t.Fatalf("expected ErrToolDenied for invalid thread ID, got %v", err)
		}
		return agent.Result{Text: "all-done"}, nil
	})
	s.Home = "/home/tester/.hive"
	s.Workspaces = ws

	in := Submit{
		Key: "root", Project: "/project", Provider: "codex", Text: "parallel test",
		Delegate: true, AutoDelegate: true,
		DelegateTargets: "agy/gemini-4-neon,claude/claude-opus-5-6,codex/gpt-6.3-astra",
	}
	v, err := s.Send(ctx, in, agent.Hooks{})
	if err != nil || v.Turn.Status != domain.Completed {
		t.Fatalf("send = (%+v, %v)", v, err)
	}
	if fallbackMergedID == "" || !reflect.DeepEqual(ws.removed, []string{ws.merged[0], fallbackMergedID}) {
		t.Fatalf("removed = %v, merged = %v, fallback = %q", ws.removed, ws.merged, fallbackMergedID)
	}
}

// The branch of the parent can move on while the child works.
func TestChildIsComparedWithTheCommitItStartedFrom(t *testing.T) {
	ctx, fixture := t.Context(), teststore.New(t)
	tools := openWaitTestService(t, fixture, nil)
	ws := &fakeIntegratorWork{}
	s := openWaitTestService(t, fixture, func(run context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key != "root" {
			return agent.Result{Text: "done"}, nil
		}
		tools.Relay = *r.Delegate
		child, err := tools.CallTool(ctx, r.Grant, "delegate_task", agent.ToolInput{Target: "claude/claude-opus-5-6", Task: "task"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tools.CallTool(ctx, r.Grant, "merge_agent", agent.ToolInput{Thread: child.(agent.Child).Thread}); err != nil {
			t.Fatal(err)
		}
		return agent.Result{Text: "done"}, nil
	})
	s.Home = "/home/tester/.hive"
	s.Workspaces = ws
	if _, err := s.Send(ctx, Submit{
		Key: "root", Project: "/project", Provider: "codex", Text: "test", Worktree: true,
		Delegate: true, AutoDelegate: true, DelegateTargets: "claude/claude-opus-5-6",
	}, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ws.bases, []string{"h-before", "h-before"}) {
		t.Errorf("compared and merged with %q", ws.bases)
	}
}
