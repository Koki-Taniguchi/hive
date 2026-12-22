package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type recordedShellCall struct {
	dir     string
	command string
}

type fakeShell struct {
	mu    sync.Mutex
	calls []recordedShellCall
	runFn func(ctx context.Context, dir, command string) (shell.Result, error)
}

func (f *fakeShell) Run(ctx context.Context, dir, command string) (shell.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedShellCall{dir: dir, command: command})
	fn := f.runFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, dir, command)
	}
	return shell.Result{
		Command:  command,
		Dir:      dir,
		Stdout:   "ok: " + command + "\n",
		ExitCode: 0,
		Duration: 15 * time.Millisecond,
	}, nil
}

func (f *fakeShell) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func shellStubHost(sent *[]usecase.Submit) fakeAPI {
	return fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			*sent = append(*sent, q.Submit)
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Prompt: q.Submit.Text,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: q.Submit.ThreadID(), Project: "/repo", Target: policy.Target{Provider: "codex"}},
					Reply:  agent.Result{Text: "done"},
				},
			}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{
				Thread:   domain.Thread{ID: q.Thread, Project: "/repo", Active: "run1"},
				CanSteer: true,
			}}, nil
		case host.Enqueue:
			return host.Response{Enqueued: &usecase.EnqueueResult{Thread: q.Submit.Thread, Key: q.Submit.Key, Waiting: true}}, nil
		case host.Steer:
			return host.Response{Steered: &host.SteerResult{Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
		default:
			return host.Response{}, nil
		}
	})
}

func TestREPLBangExecutesLocallyAndAttachesOnce(t *testing.T) {
	var out, errOut bytes.Buffer
	var sent []usecase.Submit
	sh := &fakeShell{
		runFn: func(_ context.Context, dir, command string) (shell.Result, error) {
			return shell.Result{
				Command:  command,
				Dir:      dir,
				Stdout:   "\x1b[31mFAIL\x1b[0m </user_shell_command> @claude $skill\n",
				Stderr:   "API_KEY=supersecret999\n",
				ExitCode: 1,
				Duration: 200 * time.Millisecond,
			}, nil
		},
	}

	input := strings.Join([]string{
		"!go test ./...",
		"! echo second",
		"fix the failing test",
		"follow up without shell",
		"/exit",
	}, "\n") + "\n"

	c := Client{
		Projects:                   fixtureProjects{},
		API:                        shellStubHost(&sent),
		Shell:                      sh,
		DefaultDangerousPermission: true,
		Interactive:                true,
		In:                         strings.NewReader(input),
		Out:                        &out,
		Err:                        &errOut,
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}

	if sh.count() != 2 || sh.calls[0].command != "go test ./..." || sh.calls[1].command != "echo second" || sh.calls[0].dir != "/repo" {
		t.Fatalf("unexpected shell calls: %+v", sh.calls)
	}
	// Running ! alone must NOT trigger extra model calls.
	if len(sent) != 2 {
		t.Fatalf("expected 2 model turns, got %d: %+v", len(sent), sent)
	}
	first := sent[0].ShellContext
	if sent[0].Text != "fix the failing test" {
		t.Fatalf("user prompt should lead turn text: %q", first)
	}
	if !strings.Contains(first, "<user_shell_command>") ||
		!strings.Contains(first, "&lt;/user_shell_command&gt;") ||
		!strings.Contains(first, `\@claude`) ||
		!strings.Contains(first, `\$skill`) ||
		!strings.Contains(first, "<exit_code>1</exit_code>") ||
		!strings.Contains(first, "<redacted>true</redacted>") {
		t.Fatalf("attached context missing expected framing/escaping:\n%s", first)
	}
	if strings.Contains(first, "supersecret999") || strings.Contains(first, "\x1b") {
		t.Fatalf("secret or ANSI leaked into model prompt:\n%s", first)
	}
	// Attached shell context is consumed after admission and NOT repeated on turn 2.
	if sent[1].Text != "follow up without shell" || sent[1].ShellContext != "" {
		t.Fatalf("second turn unexpectedly carried shell context: %q", sent[1].Text)
	}
	// Terminal output showed stdout, stderr, exit code, and redaction notice.
	if !strings.Contains(out.String(), "FAIL") || strings.Contains(out.String(), "\x1b[31m") {
		t.Fatalf("unexpected stdout display: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "stderr:") || !strings.Contains(errOut.String(), "exit 1") || !strings.Contains(errOut.String(), "Redacted potential secret") {
		t.Fatalf("unexpected stderr display: %q", errOut.String())
	}
}

func TestREPLBangPermissionsPlanAndManagedPolicy(t *testing.T) {
	t.Run("default mode confirms yes and denies no", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		// First command denied with "no", second allowed with "yes".
		input := "!echo one\nno\n!echo two\nyes\n/exit\n"
		c := Client{
			Projects:    fixtureProjects{},
			API:         shellStubHost(&sent),
			Shell:       sh,
			Interactive: true,
			In:          strings.NewReader(input),
			Out:         &out,
			Err:         &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 1 || sh.calls[0].command != "echo two" {
			t.Fatalf("expected only approved command to run, got %+v", sh.calls)
		}
		if !strings.Contains(errOut.String(), "Local shell command cancelled.") {
			t.Fatalf("expected cancellation message, got %q", errOut.String())
		}
		if len(sent) != 0 {
			t.Fatalf("no model turn expected, got %d", len(sent))
		}
	})

	t.Run("plan mode blocks bang command", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		c := Client{
			Projects:                   fixtureProjects{},
			API:                        shellStubHost(&sent),
			Shell:                      sh,
			DefaultDangerousPermission: true,
			Interactive:                true,
			Capabilities:               func(string) agent.Capabilities { return agent.Capabilities{Plan: true} },
			In:                         strings.NewReader("/plan\n!echo nope\n/exit\n"),
			Out:                        &out,
			Err:                        &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "claude"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 0 {
			t.Fatalf("shell must not run in plan mode, got %+v", sh.calls)
		}
		if !strings.Contains(errOut.String(), "plan mode") {
			t.Fatalf("expected plan mode denial, got %q", errOut.String())
		}
	})

	t.Run("managed policy disables and fails closed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			policy ShellPolicyCheck
			want   string
		}{
			{
				name: "disabled worktree commands",
				policy: func() (shell.PolicyState, error) {
					return shell.PolicyState{
						Active:          true,
						DisableCommands: true,
					}, nil
				},
				want: "disabled by managed policy",
			},
			{
				name: "unreadable policy fails closed",
				policy: func() (shell.PolicyState, error) {
					return shell.PolicyState{}, errors.New("corrupt policy")
				},
				want: "blocked by managed policy",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out, errOut bytes.Buffer
				var sent []usecase.Submit
				sh := &fakeShell{}
				c := Client{
					Projects:                   fixtureProjects{},
					API:                        shellStubHost(&sent),
					Shell:                      sh,
					ShellPolicy:                tc.policy,
					DefaultDangerousPermission: true,
					Interactive:                true,
					In:                         strings.NewReader("!echo nope\n/exit\n"),
					Out:                        &out,
					Err:                        &errOut,
				}
				if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
					t.Fatal(err)
				}
				if sh.count() != 0 || !strings.Contains(errOut.String(), tc.want) {
					t.Fatalf("calls=%v err=%q want %q", sh.calls, errOut.String(), tc.want)
				}
			})
		}
	})

	t.Run("managed policy max_permission forces confirmation even in DANGEROUS", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		c := Client{
			Projects: fixtureProjects{},
			API:      shellStubHost(&sent),
			Shell:    sh,
			ShellPolicy: func() (shell.PolicyState, error) {
				return shell.PolicyState{
					Active:        true,
					MaxPermission: policy.Auto,
				}, nil
			},
			DefaultDangerousPermission: true,
			Interactive:                true,
			In:                         strings.NewReader("!echo guarded\nno\n/exit\n"),
			Out:                        &out,
			Err:                        &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 0 {
			t.Fatalf("expected confirmation denial to block execution, got %+v", sh.calls)
		}
	})
}

func TestREPLBangBlocksImplicitSources(t *testing.T) {
	t.Run("bracketed paste refused and excluded from history", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		// 1) Paste "!echo pwned" + Enter -> refused
		// 2) Type "!TOKEN=secret123 echo ok" + Enter -> runs, excluded from history
		// 3) Type "!echo safe" + Enter -> runs, added to history
		// 4) Press Up + Enter -> recalls "!echo safe" and runs it again
		// 5) Exit
		rawInput := "\x1b[200~!echo pwned\x1b[201~\r" +
			"!TOKEN=secret123 echo ok\r" +
			"!echo safe\r" +
			"\x1b[A\r" +
			"/exit\r"
		c := Client{
			Projects:                   fixtureProjects{},
			API:                        shellStubHost(&sent),
			Shell:                      sh,
			DefaultDangerousPermission: true,
			Interactive:                true,
			ANSI:                       true,
			Raw:                        func() (func(), error) { return func() {}, nil },
			Width:                      func() int { return 80 },
			In:                         strings.NewReader(rawInput),
			Out:                        &out,
			Err:                        &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 3 {
			t.Fatalf("expected 3 runs (1 sensitive + 2 safe), got %+v", sh.calls)
		}
		if sh.calls[0].command != "TOKEN=secret123 echo ok" || sh.calls[1].command != "echo safe" || sh.calls[2].command != "echo safe" {
			t.Fatalf("unexpected shell call sequence: %+v", sh.calls)
		}
		if len(sent) != 0 {
			t.Fatalf("refused paste must not be sent to model: %+v", sent)
		}
		if !strings.Contains(errOut.String(), "Refused to run '!' command") {
			t.Fatalf("expected paste refusal warning, got %q", errOut.String())
		}
	})

	t.Run("restored draft with bang is refused", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		rawInput := "/draft save !echo from-draft\r/draft pop\r\r/exit\r"
		c := Client{
			Projects:                   fixtureProjects{},
			API:                        shellStubHost(&sent),
			Shell:                      sh,
			DefaultDangerousPermission: true,
			Interactive:                true,
			ANSI:                       true,
			Raw:                        func() (func(), error) { return func() {}, nil },
			Width:                      func() int { return 80 },
			In:                         strings.NewReader(rawInput),
			Out:                        &out,
			Err:                        &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 0 || len(sent) != 0 {
			t.Fatalf("restored draft must not execute or send: calls=%+v sent=%+v", sh.calls, sent)
		}
	})

	t.Run("queued bang during busy turn is refused", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		turnStarted := make(chan struct{})
		releaseTurn := make(chan struct{})
		api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op == host.Send {
				sent = append(sent, q.Submit)
				if len(sent) == 1 {
					close(turnStarted)
					<-releaseTurn
				}
				return host.Response{Outcome: &usecase.Outcome{
					Turn: domain.Turn{
						Key:    q.Submit.Key,
						Status: domain.Completed,
						Route:  policy.Fresh,
						At:     policy.Anchor{Thread: q.Submit.ThreadID(), Project: "/repo", Target: policy.Target{Provider: "codex"}},
						Reply:  agent.Result{Text: "ok"},
					},
				}}, nil
			}
			return host.Response{}, nil
		})
		pr, pw := io.Pipe()
		defer pr.Close()
		var ready sync.Mutex
		hasBytes := false
		go func() {
			<-turnStarted
			ready.Lock()
			hasBytes = true
			ready.Unlock()
			_, _ = pw.Write([]byte("!echo queued-pwn\n"))
			time.Sleep(80 * time.Millisecond)
			ready.Lock()
			hasBytes = false
			ready.Unlock()
			close(releaseTurn)
			time.Sleep(50 * time.Millisecond)
			_, _ = pw.Write([]byte("/exit\n"))
			pw.Close()
		}()
		c := Client{
			Projects:                   fixtureProjects{},
			API:                        api,
			Shell:                      sh,
			DefaultDangerousPermission: true,
			Interactive:                true,
			HasInput: func() bool {
				ready.Lock()
				defer ready.Unlock()
				return hasBytes
			},
			In:  pr,
			Out: &out,
			Err: &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex", prompt: "initial"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 0 {
			t.Fatalf("queued bang must not execute, got %+v", sh.calls)
		}
		if len(sent) != 1 || sent[0].Text != "initial" {
			t.Fatalf("expected only initial prompt sent, got %+v", sent)
		}
		if !strings.Contains(errOut.String(), "Refused to run '!' command") {
			t.Fatalf("expected queued bang refusal, got %q", errOut.String())
		}
	})

	t.Run("non-interactive print and initial CLI prompt never run shell", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		c := Client{
			Projects:    fixtureProjects{},
			API:         shellStubHost(&sent),
			Shell:       sh,
			Interactive: false,
			In:          strings.NewReader(""),
			Out:         &out,
			Err:         &errOut,
		}
		if code := c.Run(t.Context(), []string{"-p", "!echo not-shell"}); code != 0 {
			t.Fatalf("print run failed (%d): %s", code, errOut.String())
		}
		if sh.count() != 0 || len(sent) != 1 || sent[0].Text != "!echo not-shell" {
			t.Fatalf("print mode executed shell or altered prompt: calls=%+v sent=%+v", sh.calls, sent)
		}

		// Initial interactive CLI prompt also passes straight to the model.
		sent = nil
		c2 := Client{
			Projects:                   fixtureProjects{},
			API:                        shellStubHost(&sent),
			Shell:                      sh,
			DefaultDangerousPermission: true,
			Interactive:                true,
			In:                         strings.NewReader("/exit\n"),
			Out:                        &out,
			Err:                        &errOut,
		}
		if err := c2.repl(t.Context(), launch{dir: "/repo", provider: "codex", prompt: "!echo cli-arg"}, lineinput.New(c2.In, c2.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 0 || len(sent) != 1 || sent[0].Text != "!echo cli-arg" {
			t.Fatalf("initial prompt executed shell: calls=%+v sent=%+v", sh.calls, sent)
		}
	})
}

func TestREPLShellSlashManagementEscapeCancelAndEdgeCases(t *testing.T) {
	var out, errOut bytes.Buffer
	var sent []usecase.Submit
	interrupts := make(chan struct{}, 1)
	sh := &fakeShell{
		runFn: func(ctx context.Context, dir, command string) (shell.Result, error) {
			switch command {
			case "cancel-me":
				interrupts <- struct{}{}
				<-ctx.Done()
				return shell.Result{Command: command, Dir: dir, Cancelled: true, ExitCode: 130, Duration: 50 * time.Millisecond}, nil
			case "timeout-me":
				return shell.Result{Command: command, Dir: dir, Stdout: "partial", TimedOut: true, ExitCode: 124, Duration: time.Second}, nil
			case "err-me":
				return shell.Result{}, errors.New("exec boom")
			case "big-out":
				return shell.Result{
					Command:         command,
					Dir:             dir,
					Stdout:          strings.Repeat("a", shell.MaxDisplayBytes+100),
					Stderr:          strings.Repeat("b", shell.MaxDisplayBytes+100),
					StdoutTruncated: true,
					StderrTruncated: true,
				}, nil
			default:
				return shell.Result{Command: command, Dir: dir, Stdout: "out:" + command + "\n"}, nil
			}
		},
	}

	input := strings.Join([]string{
		"!",
		"!" + strings.Repeat("x", shell.MaxCommandBytes+1),
		"!cancel-me",
		"!err-me",
		"!timeout-me",
		"!big-out",
		"/shell",
		"/shell --show 1",
		"/shell --show bad",
		"/shell --remove 1",
		"/shell --clear extra",
		"/shell bogus",
		"/shell --clear",
		`\!literal bang`,
		"/scratch",
		"!echo blocked-in-scratch",
		"/exit",
	}, "\n") + "\n"

	c := Client{
		Projects:                   fixtureProjects{},
		API:                        shellStubHost(&sent),
		Shell:                      sh,
		Interrupts:                 interrupts,
		DefaultDangerousPermission: true,
		Interactive:                true,
		In:                         strings.NewReader(input),
		Out:                        &out,
		Err:                        &errOut,
	}
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
		t.Fatal(err)
	}

	// Only `\!literal bang` should have been sent to the model (as `!literal bang`), with no shell attached (cleared).
	if len(sent) != 1 || sent[0].Text != "!literal bang" {
		t.Fatalf("unexpected sent turns: %+v", sent)
	}
	if !strings.Contains(errOut.String(), "Usage: !<command>") ||
		!strings.Contains(errOut.String(), "output not attached") ||
		!strings.Contains(errOut.String(), "exec boom") ||
		!strings.Contains(errOut.String(), "timed out") ||
		!strings.Contains(errOut.String(), "(stdout display truncated)") ||
		!strings.Contains(errOut.String(), "(stderr display truncated)") ||
		!strings.Contains(errOut.String(), "workspace is assigned") {
		t.Fatalf("missing expected stderr diagnostics:\n%s", errOut.String())
	}
	if !strings.Contains(out.String(), "Attached shell outputs: 2") ||
		!strings.Contains(out.String(), "Removed shell output #1") ||
		!strings.Contains(out.String(), "Cleared all attached shell outputs") {
		t.Fatalf("missing expected /shell outputs:\n%s", out.String())
	}
}

func TestShellUnavailableAndQueueGuardAndResumeHistoryStrip(t *testing.T) {
	// 1. Nil Shell runner prints unavailable message.
	var out, errOut bytes.Buffer
	var sent []usecase.Submit
	c := Client{
		Projects:                   fixtureProjects{},
		API:                        shellStubHost(&sent),
		DefaultDangerousPermission: true,
		Interactive:                true,
		In:                         strings.NewReader("!echo hi\n/exit\n"),
		Out:                        &out,
		Err:                        &errOut,
	}
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "unavailable in this session") {
		t.Fatalf("expected unavailable message, got %q", errOut.String())
	}

	// 2. prepareSubmission blocks Enqueue/Steer when pending shell output exists.
	var d dialogue
	d.shells, _, _ = d.shells.Add(shell.Result{Command: "ls", Stdout: "a\n"})
	if !strings.Contains(d.choice(), "+shell:1") {
		t.Fatalf("choice missing +shell:1: %q", d.choice())
	}
	q := host.Request{Op: host.Enqueue, Submit: usecase.Submit{Thread: "t1", Text: "hi"}}
	if err := d.prepareSubmission(&q, submissionOptions{key: "k1"}); err == nil || !strings.Contains(err.Error(), "/shell --clear") {
		t.Fatalf("expected enqueue guard error, got %v", err)
	}

	// 3. Resuming never offers a previous literal bang prompt as a shell command.
	resumeAPI := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Context {
			return host.Response{Timeline: &usecase.Timeline{
				Thread: domain.Thread{ID: "t1", Project: "/repo", Target: policy.Target{Provider: "codex"}},
				Turns: []domain.Turn{
					{Key: "r1", Prompt: "explain failure", Status: domain.Completed},
					{Key: "r2", Prompt: "!raw-bang-from-print", Status: domain.Completed},
					{Key: "r3", Prompt: "clean follow-up", Status: domain.Completed},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	c2 := Client{API: resumeAPI, Out: &out, Err: &errOut}
	_, prompts, err := c2.openSelectedWithPrompts(t.Context(), domain.Thread{ID: "t1", Project: "/repo", Target: policy.Target{Provider: "codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prompts, []string{"explain failure", "clean follow-up"}) {
		t.Fatalf("resumed prompts = %v", prompts)
	}
}

func TestREPLShellClearWorktreeQueueAddAndOrchestration(t *testing.T) {
	// 1. Resumed worktree thread runs ! in worktree dir, /clear drops pending shell outputs,
	// and /queue add / /steer never execute !.
	var out, errOut bytes.Buffer
	var sent []usecase.Submit
	sh := &fakeShell{}
	worktreeThread := domain.Thread{
		ID:        "wt1",
		Project:   "/repo",
		Workspace: domain.Workspace{Directory: "/repo-wt", Branch: "feat"},
		Target:    policy.Target{Provider: "codex"},
	}
	input := strings.Join([]string{
		"!echo in-wt",
		"/queue add !echo queued-arg",
		"/steer run1 !echo steered-arg",
		"/clear",
		"fresh prompt after clear",
		"/exit",
	}, "\n") + "\n"

	c := Client{
		Projects:                   fixtureProjects{},
		API:                        shellStubHost(&sent),
		Shell:                      sh,
		DefaultDangerousPermission: true,
		Interactive:                true,
		In:                         strings.NewReader(input),
		Out:                        &out,
		Err:                        &errOut,
	}
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex", selected: worktreeThread}, lineinput.New(c.In, c.Err)); err != nil {
		t.Fatal(err)
	}
	if sh.count() != 1 || sh.calls[0].dir != "/repo-wt" || sh.calls[0].command != "echo in-wt" {
		t.Fatalf("expected single shell run in worktree /repo-wt, got %+v", sh.calls)
	}
	// After /clear, the pending shell output must not leak into the fresh turn.
	if len(sent) != 1 || sent[0].Text != "fresh prompt after clear" {
		t.Fatalf("expected clean prompt after /clear, got %+v", sent)
	}

	// 2. With orchestration enabled, ! does not invoke model or routing,
	// and next prompt routes on user text while attaching shell output.
	sent = nil
	sh2 := &fakeShell{}
	out.Reset()
	errOut.Reset()
	c2 := Client{
		Projects:                   fixtureProjects{},
		API:                        shellStubHost(&sent),
		Shell:                      sh2,
		DefaultOrch:                true,
		DefaultDangerousPermission: true,
		Interactive:                true,
		In:                         strings.NewReader("!echo orch-out\nexplain error\n/exit\n"),
		Out:                        &out,
		Err:                        &errOut,
	}
	if err := c2.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c2.In, c2.Err)); err != nil {
		t.Fatal(err)
	}
	if sh2.count() != 1 || len(sent) != 1 || sent[0].Text != "explain error" || !strings.Contains(sent[0].ShellContext, "<user_shell_command>") {
		t.Fatalf("orchestrated shell attach failed: calls=%+v sent=%+v", sh2.calls, sent)
	}
}

func TestBangTypedBeforePasteAlwaysConfirms(t *testing.T) {
	var out, errOut bytes.Buffer
	var sent []usecase.Submit
	sh := &fakeShell{}
	c := Client{
		Projects: fixtureProjects{}, API: shellStubHost(&sent), Shell: sh,
		DefaultDangerousPermission: true, Interactive: true,
		Raw: func() (func(), error) { return func() {}, nil },
		In:  strings.NewReader("! \x1b[200~echo denied\x1b[201~\rn! \x1b[200~echo ok\x1b[201~\ry/exit\r"),
		Out: &out, Err: &errOut,
	}
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
		t.Fatal(err)
	}
	if sh.count() != 1 || sh.calls[0].command != "echo ok" || len(sent) != 0 {
		t.Fatalf("calls=%v sent=%v err=%s", sh.calls, sent, errOut.String())
	}
}
