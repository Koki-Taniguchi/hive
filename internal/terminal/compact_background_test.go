package terminal

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/check"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type bgCompactHarness struct {
	out, errBuf      lockedBuffer
	editorEntered    chan struct{}
	editorExited     chan struct{}
	compactorStarted chan struct{}
	compactorRelease chan struct{}
	compactorExited  chan struct{}
	compactApplied   chan struct{}
	secondSent       chan struct{}
	interrupts       chan struct{}

	mu                sync.Mutex
	order             []string
	compactorCanceled bool
	compactCalls      int
	compactorErr      error
	highCtxFirst      bool
	highCtxAll        bool
	onFirstSend       func()
}

func newBGCompactHarness() *bgCompactHarness {
	return &bgCompactHarness{
		editorEntered:    make(chan struct{}, 8),
		editorExited:     make(chan struct{}, 8),
		compactorStarted: make(chan struct{}),
		compactorRelease: make(chan struct{}),
		compactorExited:  make(chan struct{}),
		compactApplied:   make(chan struct{}, 4),
		secondSent:       make(chan struct{}, 4),
		interrupts:       make(chan struct{}, 2),
		highCtxFirst:     true,
	}
}

func (h *bgCompactHarness) api() host.Executor {
	capVal := int64(200_000)
	highCtx := int64(170_000) // 85% >= 80%
	lowCtx := int64(40_000)   // 20% < 80%
	var compactorOnce sync.Once
	var exitedOnce sync.Once
	var userSends int

	return fakeAPI(func(ctx context.Context, q host.Request, ev host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			return host.Response{}, nil
		case host.Context:
			return host.Response{
				Timeline: &usecase.Timeline{
					Thread: domain.Thread{ID: "th-1", Project: testProject},
					Turns:  []domain.Turn{{Key: "k1", Prompt: "first", Reply: agent.Result{Text: "done 1"}}},
				},
			}, nil
		case host.Send:
			if strings.Contains(q.Submit.Text, "<conversation_history>") {
				defer exitedOnce.Do(func() { close(h.compactorExited) })
				h.mu.Lock()
				h.order = append(h.order, "compactor")
				compErr := h.compactorErr
				h.mu.Unlock()
				compactorOnce.Do(func() { close(h.compactorStarted) })
				select {
				case <-h.compactorRelease:
					if compErr != nil {
						return host.Response{}, compErr
					}
					return host.Response{
						Outcome: &usecase.Outcome{
							Turn: domain.Turn{
								At:    policy.Anchor{Thread: "tmp-compact"},
								Reply: agent.Result{Text: "## Goal & Constraints\nKeep going"},
							},
						},
					}, nil
				case <-ctx.Done():
					h.mu.Lock()
					h.compactorCanceled = true
					h.mu.Unlock()
					return host.Response{}, ctx.Err()
				}
			}
			h.mu.Lock()
			userSends++
			n := userSends
			h.order = append(h.order, "send:"+q.Submit.Text)
			onFirst := h.onFirstSend
			useHigh := h.highCtxAll || (h.highCtxFirst && n == 1)
			h.mu.Unlock()
			if ev.Started != nil {
				ev.Started("th-1", q.Submit.Key)
			}
			if n == 1 && onFirst != nil {
				onFirst()
			}
			if n == 2 {
				select {
				case h.secondSent <- struct{}{}:
				default:
				}
			}
			ctxUsed := lowCtx
			if useHigh {
				ctxUsed = highCtx
			}
			return answerFor(q, domain.Turn{
				Key:    "turn-" + q.Submit.Text,
				Status: domain.Completed,
				Reply: agent.Result{
					Text:  "reply-" + q.Submit.Text,
					Usage: agent.Usage{Context: &ctxUsed, Capacity: &capVal},
				},
			}), nil
		case host.Organize:
			return host.Response{}, nil
		case host.Compact:
			h.mu.Lock()
			h.compactCalls++
			h.order = append(h.order, "compact")
			h.mu.Unlock()
			select {
			case h.compactApplied <- struct{}{}:
			default:
			}
			return host.Response{Compacted: 1}, nil
		case host.Ask:
			h.mu.Lock()
			h.order = append(h.order, "ask:"+q.Submit.Text)
			h.mu.Unlock()
			return host.Response{
				Aside: &usecase.Aside{
					Target: policy.Target{Provider: "codex", Model: "gpt-6.3-astra"},
					Text:   "aside answer",
				},
			}, nil
		}
		return host.Response{}, nil
	})
}

func (h *bgCompactHarness) client() Client {
	return Client{
		API:                h.api(),
		Out:                &h.out,
		Err:                &h.errBuf,
		Interrupts:         h.interrupts,
		DefaultOrch:        true,
		DefaultAutoCompact: true,
		Raw: func() (func(), error) {
			h.editorEntered <- struct{}{}
			return func() { h.editorExited <- struct{}{} }, nil
		},
	}
}

func (h *bgCompactHarness) snapshotOrder() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.order)
}

func TestAutoCompactBackgroundEditorOfferedAndJoinedBeforeNextSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()

		h := newBGCompactHarness()
		c := h.client()

		done := make(chan error, 1)
		go func() {
			done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
		}()

		// Compactor starts, and the interactive editor is offered while it is still blocked.
		<-h.compactorStarted
		synctest.Wait()
		select {
		case <-h.editorEntered:
		default:
			t.Fatal("editor was not offered while compactor call was still blocked")
		}

		// Background job must not write its own output while the editor owns the screen.
		duringEdit := h.errBuf.String() + h.out.String()
		if !strings.Contains(duringEdit, "Context reached 85%") || !strings.Contains(duringEdit, "background") {
			t.Fatalf("expected background auto-compact notice, got %q", duringEdit)
		}
		if strings.Contains(duringEdit, "Compacting 1 turn(s)") || strings.Contains(duringEdit, "Compacted 1 turn(s)") {
			t.Fatalf("compactor wrote output while editor owned screen: %q", duringEdit)
		}

		// User submits the next message; REPL must wait for compaction before sending it.
		if _, err := io.WriteString(pw, "second\r"); err != nil {
			t.Fatal(err)
		}
		<-h.editorExited
		synctest.Wait()

		if slices.Contains(h.snapshotOrder(), "send:second") {
			t.Fatalf("second message was sent before compaction finished: %v", h.snapshotOrder())
		}

		// Release compactor: compact must be applied before "second" is sent.
		close(h.compactorRelease)
		<-h.editorEntered
		if _, err := io.WriteString(pw, "/exit\r"); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("repl returned error: %v", err)
		}

		wantOrder := []string{"send:first", "compactor", "compact", "send:second"}
		if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
			t.Fatalf("API call order = %v, want %v", got, wantOrder)
		}

		combined := h.errBuf.String() + h.out.String()
		if strings.Count(combined, "Compacted 1 turn(s)") != 1 {
			t.Fatalf("expected compaction output once, got:\n%s", combined)
		}
		if strings.Count(combined, "Compacting 1 turn(s)") != 1 {
			t.Fatalf("expected compactor progress once, got:\n%s", combined)
		}
	})
}

func TestAutoCompactBackgroundFinishedBeforeSubmitPrintsOnceOnJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()

		h := newBGCompactHarness()
		c := h.client()

		done := make(chan error, 1)
		go func() {
			done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
		}()

		<-h.compactorStarted
		<-h.editorEntered

		// Compactor completes while the editor still owns the screen.
		close(h.compactorRelease)
		<-h.compactApplied
		<-h.compactorExited

		// Output must still be buffered until join.
		if got := h.errBuf.String() + h.out.String(); strings.Contains(got, "Compacted 1 turn(s)") {
			t.Fatalf("compaction output appeared before join:\n%s", got)
		}

		if _, err := io.WriteString(pw, "second\r"); err != nil {
			t.Fatal(err)
		}
		<-h.editorEntered
		if _, err := io.WriteString(pw, "/exit\r"); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("repl returned error: %v", err)
		}

		if got := h.errBuf.String(); strings.Count(got, "Compacted 1 turn(s)") != 1 {
			t.Fatalf("expected compaction output once on join, got:\n%s", got)
		}
	})
}

func TestAutoCompactBackgroundCtrlCDuringJoinCancelsAndSendsLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()

		h := newBGCompactHarness()
		c := h.client()
		c.ANSI = true
		c.Width = func() int { return 80 }

		done := make(chan error, 1)
		go func() {
			done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
		}()

		<-h.compactorStarted
		<-h.editorEntered

		if _, err := io.WriteString(pw, "second\r"); err != nil {
			t.Fatal(err)
		}
		<-h.editorExited
		// Wait until join has started the spinner and is blocked in select.
		synctest.Wait()

		h.interrupts <- struct{}{}
		<-h.compactorExited
		<-h.secondSent
		<-h.editorEntered

		if _, err := io.WriteString(pw, "/exit\r"); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("repl returned error: %v", err)
		}

		h.mu.Lock()
		canceled := h.compactorCanceled
		compactCalls := h.compactCalls
		h.mu.Unlock()
		if !canceled {
			t.Fatal("expected compactor context to be canceled by Ctrl+C")
		}
		if compactCalls != 0 {
			t.Fatalf("expected no host.Compact call after cancel, got %d", compactCalls)
		}
		wantOrder := []string{"send:first", "compactor", "send:second"}
		if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
			t.Fatalf("API call order = %v, want %v", got, wantOrder)
		}
		stderr := withoutSGR(h.errBuf.String())
		if !strings.Contains(stderr, "Compacting") || !strings.Contains(stderr, "Cancelled auto-compaction.") {
			t.Fatalf("expected spinner and cancellation notice, got:\n%s", stderr)
		}
		if strings.Contains(stderr, "falling back to boundary compaction") || strings.Contains(stderr, "Compacted 1 turn(s)") {
			t.Fatalf("unexpected fallback or completion output after cancel:\n%s", stderr)
		}
	})
}

func TestAutoCompactBackgroundExitCancelsAndLeavesNoGoroutine(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leave func(t *testing.T, pw *io.PipeWriter, cancel context.CancelFunc)
	}{
		{
			name: "/exit",
			leave: func(t *testing.T, pw *io.PipeWriter, _ context.CancelFunc) {
				if _, err := io.WriteString(pw, "/exit\r"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "EOF",
			leave: func(_ *testing.T, pw *io.PipeWriter, _ context.CancelFunc) {
				_ = pw.Close()
			},
		},
		{
			name: "ctx done during join",
			leave: func(t *testing.T, pw *io.PipeWriter, cancel context.CancelFunc) {
				if _, err := io.WriteString(pw, "second\r"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				cancel()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pr, pw := io.Pipe()
				defer pw.Close()

				h := newBGCompactHarness()
				c := h.client()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				done := make(chan error, 1)
				go func() {
					done <- c.repl(ctx, launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
				}()

				<-h.compactorStarted
				<-h.editorEntered

				tc.leave(t, pw, cancel)

				err := <-done
				if tc.name == "ctx done during join" {
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("expected context.Canceled, got %v", err)
					}
				} else if err != nil {
					t.Fatalf("repl returned error: %v", err)
				}

				// The compactor goroutine must already have exited when repl returned.
				select {
				case <-h.compactorExited:
				default:
					t.Fatal("compactor goroutine outlived repl")
				}
				h.mu.Lock()
				canceled := h.compactorCanceled
				compactCalls := h.compactCalls
				h.mu.Unlock()
				if !canceled || compactCalls != 0 {
					t.Fatalf("canceled=%v compactCalls=%d, want true and 0", canceled, compactCalls)
				}
			})
		})
	}
}

func TestAutoCompactPlainInputUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBGCompactHarness()
		c := h.client()
		c.Raw = nil // plain/piped input: ed == nil

		readCalled := make(chan struct{}, 4)
		reader := newChanLineReader()
		wrapped := &observingLineReader{inner: reader, onRead: func() { readCalled <- struct{}{} }}

		done := make(chan error, 1)
		go func() {
			done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, wrapped)
		}()

		<-h.compactorStarted
		synctest.Wait()

		// Plain input stays in the foreground: ReadLine must not be called while compactor is blocked.
		select {
		case <-readCalled:
			t.Fatal("plain input proceeded to ReadLine while foreground auto-compaction was blocked")
		default:
		}

		stderr := h.errBuf.String()
		if !strings.Contains(stderr, "✦ Context reached 85%") || !strings.Contains(stderr, "— auto-compacting...") || strings.Contains(stderr, "background") {
			t.Fatalf("unexpected plain-input auto-compact notice:\n%s", stderr)
		}

		close(h.compactorRelease)
		<-readCalled
		reader.push("second")
		<-readCalled
		reader.push("/exit")
		if err := <-done; err != nil {
			t.Fatalf("repl returned error: %v", err)
		}

		wantOrder := []string{"send:first", "compactor", "compact", "send:second"}
		if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
			t.Fatalf("API call order = %v, want %v", got, wantOrder)
		}
		if !strings.Contains(h.out.String(), "Compacted 1 turn(s)") {
			t.Fatalf("expected foreground compaction result on stdout, got:\n%s", h.out.String())
		}
	})
}

type observingLineReader struct {
	inner  lineReader
	onRead func()
}

func (r *observingLineReader) ReadLine(ctx context.Context) (string, error) {
	r.onRead()
	return r.inner.ReadLine(ctx)
}

func TestAutoCompactBackgroundPostponesReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()

		h := newBGCompactHarness()
		c := h.client()
		var reloadCalls atomic.Int32
		reloadCalled := make(chan struct{}, 2)
		c.ReloadIfUpdated = func(ReloadState) error {
			reloadCalls.Add(1)
			reloadCalled <- struct{}{}
			return nil
		}

		done := make(chan error, 1)
		go func() {
			done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
		}()

		<-h.compactorStarted
		<-h.editorEntered

		// ReloadIfUpdated must NOT run while background compaction is pending.
		if got := reloadCalls.Load(); got != 0 {
			t.Fatalf("ReloadIfUpdated ran %d time(s) while compaction was pending", got)
		}

		// Empty line leaves the job pending, so reload must still stay postponed.
		if _, err := io.WriteString(pw, "\r"); err != nil {
			t.Fatal(err)
		}
		<-h.editorExited
		<-h.editorEntered
		if got := reloadCalls.Load(); got != 0 {
			t.Fatalf("ReloadIfUpdated ran %d time(s) on empty enter while compaction was pending", got)
		}

		// Submit a line, let compaction finish and join, then verify reload runs at the next idle boundary.
		if _, err := io.WriteString(pw, "second\r"); err != nil {
			t.Fatal(err)
		}
		<-h.editorExited
		close(h.compactorRelease)

		<-reloadCalled
		<-h.editorEntered
		if _, err := io.WriteString(pw, "/exit\r"); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("repl returned error: %v", err)
		}
		if got := reloadCalls.Load(); got != 1 {
			t.Fatalf("expected ReloadIfUpdated once after join, got %d", got)
		}
	})
}

func TestAutoCompactBackgroundQueuedCheckRepairFallbackAndBtw(t *testing.T) {
	t.Run("queued message joins before send", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()

			var hasInput atomic.Bool
			h := newBGCompactHarness()
			turn1Started := make(chan struct{})
			turn1Release := make(chan struct{})
			h.onFirstSend = func() {
				close(turn1Started)
				<-turn1Release
			}
			c := h.client()
			c.HasInput = hasInput.Load

			done := make(chan error, 1)
			go func() {
				done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
			}()

			<-turn1Started
			// Queue a follow-up message while turn 1 is still running; io.Pipe
			// unblocks once busyQueue reads the line.
			hasInput.Store(true)
			if _, err := io.WriteString(pw, "queued next\n"); err != nil {
				t.Fatal(err)
			}
			hasInput.Store(false)
			synctest.Wait()
			close(turn1Release)

			// Compactor starts in background; queued message must wait for join before sending.
			<-h.compactorStarted
			synctest.Wait()
			if slices.Contains(h.snapshotOrder(), "send:queued next") {
				t.Fatalf("queued message sent before compaction applied: %v", h.snapshotOrder())
			}

			close(h.compactorRelease)
			<-h.secondSent
			<-h.editorEntered
			if _, err := io.WriteString(pw, "/exit\r"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("repl returned error: %v", err)
			}

			wantOrder := []string{"send:first", "compactor", "compact", "send:queued next"}
			if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
				t.Fatalf("API call order = %v, want %v", got, wantOrder)
			}
		})
	})

	t.Run("check repair joins before send", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()

			fc := newFakeChecks()
			fc.rules[testProject] = check.Rule{Digest: "d1"}
			fc.configs[testProject] = check.Config{Path: testProject + "/hk.pkl", Digest: "d1"}
			fc.snaps[testProject] = check.Snapshot{Head: "h1", Dirty: map[string]string{}}
			fc.runFn = func(_ context.Context, _ string, _ check.Rule, _ check.Config, _ []string) check.Result {
				if fc.runCount() == 1 {
					return check.Result{Status: check.Failed, Steps: []check.Step{{Name: "lint", Output: "a.go:1: err"}}}
				}
				return check.Result{Status: check.Passed}
			}

			h := newBGCompactHarness()
			h.onFirstSend = func() {
				fc.setDirty(testProject, "a.go", "v1")
			}
			c := h.client()
			c.Checks = fc

			done := make(chan error, 1)
			go func() {
				done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", permission: policy.WorkspaceWrite, skip: true}, lineinput.New(pr, &h.errBuf))
			}()

			// Repair prompt does not go through the editor, yet must still join background compaction.
			<-h.compactorStarted
			synctest.Wait()
			if len(h.snapshotOrder()) != 2 {
				t.Fatalf("repair turn started before compaction finished: %v", h.snapshotOrder())
			}

			close(h.compactorRelease)
			<-h.secondSent
			<-h.editorEntered
			if _, err := io.WriteString(pw, "/exit\r"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("repl returned error: %v", err)
			}

			order := h.snapshotOrder()
			compactIdx := slices.Index(order, "compact")
			repairIdx := -1
			for i, item := range order {
				if strings.HasPrefix(item, "send:") && strings.Contains(item, "attempt 1 of 3") {
					repairIdx = i
				}
			}
			if compactIdx < 0 || repairIdx < 0 || compactIdx > repairIdx {
				t.Fatalf("expected compact before repair send, got order %v", order)
			}
		})
	})

	t.Run("failure fallback and /btw exemption", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()

			h := newBGCompactHarness()
			h.compactorErr = errors.New("compactor exploded")
			c := h.client()

			done := make(chan error, 1)
			go func() {
				done <- c.repl(t.Context(), launch{dir: testProject, prompt: "first", skip: true}, lineinput.New(pr, &h.errBuf))
			}()

			<-h.compactorStarted
			<-h.editorEntered

			// /btw runs without joining or canceling pending compaction.
			if _, err := io.WriteString(pw, "/btw quick question\r"); err != nil {
				t.Fatal(err)
			}
			<-h.editorExited
			<-h.editorEntered
			if !slices.Contains(h.snapshotOrder(), "ask:quick question") {
				t.Fatalf("expected /btw to run while compaction was blocked: %v", h.snapshotOrder())
			}
			// Neither do commands that leave the conversation alone.
			for _, line := range []string{"/thinking on", "/language", "/help"} {
				if _, err := io.WriteString(pw, line+"\r"); err != nil {
					t.Fatal(err)
				}
				<-h.editorExited
				<-h.editorEntered
			}

			// Now submit a real turn; compaction fails LLM and falls back to boundary compaction.
			if _, err := io.WriteString(pw, "second\r"); err != nil {
				t.Fatal(err)
			}
			<-h.editorExited
			close(h.compactorRelease)
			<-h.editorEntered
			if _, err := io.WriteString(pw, "/exit\r"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("repl returned error: %v", err)
			}

			wantOrder := []string{"send:first", "compactor", "ask:quick question", "compact", "send:second"}
			if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
				t.Fatalf("API call order = %v, want %v", got, wantOrder)
			}
			stderr := h.errBuf.String()
			if !strings.Contains(stderr, "falling back to boundary compaction") || !strings.Contains(stderr, "Next turn will compact 1 prior turns") {
				t.Fatalf("expected fallback warning and boundary output on join, got:\n%s", stderr)
			}
		})
	})
}

func TestAutoCompactJobEdgeCases(t *testing.T) {
	// Nil job is safe for all operations.
	var nilJob *autoCompactJob
	if nilJob.pending() {
		t.Fatal("nil job must not be pending")
	}
	nilJob.cancel()
	nilJob.join(context.Background(), Client{})

	// Background auto-compact with nil API reports unavailable and does not start a job.
	var errBuf lockedBuffer
	c := Client{Err: &errBuf}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	ac := newAutoCompactState(true)
	var job autoCompactJob
	capVal := int64(200_000)
	highCtx := int64(170_000)
	c.maybeAutoCompactAsync(context.Background(), dialogue{id: "th-1", dir: testProject}, &orch, &ac, domain.Turn{
		Key:    "t1",
		Status: domain.Completed,
		Reply:  agent.Result{Usage: agent.Usage{Context: &highCtx, Capacity: &capVal}},
	}, &job)
	if job.pending() || !strings.Contains(errBuf.String(), "compact unavailable") {
		t.Fatalf("pending=%v err=%q", job.pending(), errBuf.String())
	}

	// Canceled during saturatedProviders returns early without starting compactor LLM.
	synctest.Test(t, func(t *testing.T) {
		usageStarted := make(chan struct{})
		sendCalled := false
		api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
			switch q.Op {
			case host.Context:
				return host.Response{
					Timeline: &usecase.Timeline{
						Turns: []domain.Turn{{Key: "k1", Prompt: "hi", Reply: agent.Result{Text: "ok"}}},
					},
				}, nil
			case host.Usage:
				close(usageStarted)
				<-ctx.Done()
				return host.Response{}, ctx.Err()
			case host.Send:
				sendCalled = true
				return host.Response{}, nil
			}
			return host.Response{}, nil
		})
		var buf lockedBuffer
		cl := Client{API: api, Out: &buf, Err: &buf}
		var j autoCompactJob
		spec := compactionSpec{thread: "th-1", dir: testProject, role: domain.DefaultTeam()[0]}
		j.start(t.Context(), cl, spec)
		<-usageStarted
		j.cancel()
		if sendCalled || j.pending() {
			t.Fatalf("sendCalled=%v pending=%v", sendCalled, j.pending())
		}
	})
}

func TestAutoCompactBackgroundInLoopAndCommandsJoin(t *testing.T) {
	t.Run("direct in-loop turn starts background and /clear joins first", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()

			h := newBGCompactHarness()
			c := h.client()
			c.DefaultOrch = false
			c.Settings = func() (domain.Settings, error) { return domain.Settings{}, nil }

			done := make(chan error, 1)
			go func() {
				done <- c.repl(t.Context(), launch{dir: testProject, provider: "codex", skip: true}, lineinput.New(pr, &h.errBuf))
			}()

			<-h.editorEntered
			if _, err := io.WriteString(pw, "first\r"); err != nil {
				t.Fatal(err)
			}
			<-h.editorExited

			<-h.compactorStarted
			<-h.editorEntered

			// /clear must join compaction before clearing the thread.
			if _, err := io.WriteString(pw, "/clear\r"); err != nil {
				t.Fatal(err)
			}
			<-h.editorExited
			synctest.Wait()
			select {
			case <-h.editorEntered:
				t.Fatal("/clear ran before background compaction finished")
			default:
			}

			close(h.compactorRelease)
			<-h.compactApplied
			<-h.editorEntered
			if _, err := io.WriteString(pw, "/exit\r"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("repl returned error: %v", err)
			}

			wantOrder := []string{"send:first", "compactor", "compact"}
			if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
				t.Fatalf("API call order = %v, want %v", got, wantOrder)
			}
		})
	})

	t.Run("explicit /compact stays in foreground and joins pending auto-compact", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()

			h := newBGCompactHarness()
			c := h.client()

			done := make(chan error, 1)
			go func() {
				done <- c.repl(t.Context(), launch{dir: testProject, skip: true}, lineinput.New(pr, &h.errBuf))
			}()

			<-h.editorEntered
			if _, err := io.WriteString(pw, "first\r"); err != nil {
				t.Fatal(err)
			}
			<-h.editorExited

			<-h.compactorStarted
			<-h.editorEntered

			if _, err := io.WriteString(pw, "/compact --boundary\r"); err != nil {
				t.Fatal(err)
			}
			<-h.editorExited
			synctest.Wait()

			h.mu.Lock()
			callsBefore := h.compactCalls
			h.mu.Unlock()
			if callsBefore != 0 {
				t.Fatalf("explicit /compact ran before pending background compaction joined: calls=%d", callsBefore)
			}

			close(h.compactorRelease)
			<-h.editorEntered
			if _, err := io.WriteString(pw, "/exit\r"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("repl returned error: %v", err)
			}

			wantOrder := []string{"send:first", "compactor", "compact", "compact"}
			if got := h.snapshotOrder(); !slices.Equal(got, wantOrder) {
				t.Fatalf("API call order = %v, want %v", got, wantOrder)
			}
		})
	})
}

func TestOnlyConversationInputWaitsForCompaction(t *testing.T) {
	for line, want := range map[string]bool{
		"hello": true, "/clear": true, "/compact": true, "/status": true, "/model x": true,
		"!git status": false, "/btw why?": false, "/help all": false, "/exit": false, "/usage --all": false,
	} {
		if usesConversation(line) != want {
			t.Errorf("%q", line)
		}
	}
}

func TestCompactionRunStopsOnTheServer(t *testing.T) {
	q := host.Request{Op: host.Send, Submit: usecase.Submit{Key: "sum", Text: "summarize"}}
	for name, tc := range map[string]struct {
		cancel, deaf bool
		early        int // stops that arrive before the run is admitted
		wait         time.Duration
	}{
		"finished": {},
		"stopped":  {cancel: true},
		"early":    {cancel: true, early: 3, wait: 300 * time.Millisecond},
		"deaf":     {cancel: true, deaf: true, wait: 1500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stopped, stops := make(chan struct{}), 0
				c := Client{API: fakeAPI(func(call context.Context, got host.Request, _ host.Events) (host.Response, error) {
					if got.Op == host.Stop {
						stops++
						if got.Thread != "sum" || got.Key != "sum" {
							t.Error(got)
						}
						if tc.deaf || stops <= tc.early {
							return host.Response{}, domain.ErrStale
						}
						close(stopped)
						return host.Response{}, nil
					}
					if !tc.cancel {
						return host.Response{Compacted: 1}, nil
					}
					cancel() // like the server, go on until the stop arrives
					select {
					case <-stopped:
						return host.Response{Compacted: 1}, nil
					case <-call.Done():
						return host.Response{}, call.Err()
					}
				})}
				start := time.Now()
				r, err := c.sendStoppable(ctx, q)
				if (err != nil) != tc.deaf || (r.Compacted == 1) == tc.deaf || time.Since(start) != tc.wait {
					t.Fatal(r, err, time.Since(start))
				}
				synctest.Wait()
				if (stops > 0) != tc.cancel || !tc.deaf && stops > tc.early+1 {
					t.Fatal(stops)
				}
			})
		})
	}
}
