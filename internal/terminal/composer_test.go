package terminal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestComposerPromptAndFooter(t *testing.T) {
	c := Client{ANSI: true}
	if got := (Client{}).composerPrompt(dialogue{}, statusSummary{}); got != "> " {
		t.Fatalf("plain prompt = %q", got)
	}
	if got := (Client{}).composerPrompt(dialogue{}, statusSummary{activeRun: "r1"}); got != "> " {
		t.Fatalf("plain active prompt = %q", got)
	}
	if got := withoutSGR(c.composerPrompt(dialogue{access: permissionChoice{plan: true}}, statusSummary{})); got != "> " {
		t.Fatalf("plan prompt = %q", got)
	}
	if got := withoutSGR(c.composerPrompt(dialogue{}, statusSummary{activeRun: "r1", canSteer: true})); got != "> " {
		t.Fatalf("steer prompt = %q", got)
	}
	if got := withoutSGR(c.composerPrompt(dialogue{}, statusSummary{activeRun: "r1"})); got != "> " {
		t.Fatalf("active prompt = %q", got)
	}
	if got := withoutSGR(c.composerPrompt(dialogue{}, statusSummary{})); got != "> " {
		t.Fatalf("ansi prompt = %q", got)
	}

	batch, err := (mention.Batch{}).Attach(context.Background(), localFiles(fixtureFile), "/repo", "a.go")
	if err != nil {
		t.Fatal(err)
	}
	var info statusSummary
	info.observeThread(domain.Thread{Workspace: domain.Workspace{Branch: "feat/ui"}})
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(90)), Capacity: new(int64(100))}}})

	d := dialogue{
		id:       "th1",
		dir:      "/work/hive",
		provider: "claude",
		model:    "opus",
		access:   permissionChoice{next: policy.AcceptEdits},
		share:    true,
		global:   true,
		files:    batch,
		busy:     "queue",
	}
	wide := c.composerFooter(d, info, orchestratorState{}, 2, 160)
	for _, want := range []string{"claude/opus", "acceptEdits", "hive", "th1", "⎇ feat/ui", "ctx 90%", "+memory", "+global", "+1 files", "drafts 2", "busy=queue"} {
		if !strings.Contains(wide, want) {
			t.Errorf("wide footer missing %q in %q", want, wide)
		}
	}
	// Client.Branch supplies the current Git branch even before a thread worktree is created.
	cBranch := Client{ANSI: true, Branch: func(dir string) string {
		if dir == "/work/hive" {
			return "main"
		}
		return ""
	}}
	hive := dialogue{id: "th1", dir: "/work/hive", provider: "codex", busy: "reject"}
	var current statusSummary
	cBranch.lookupBranch(hive, &current)
	withBranch := withoutSGR(cBranch.composerFooter(hive, current, orchestratorState{}, 0, 120))
	if row1, _, _ := strings.Cut(withBranch, "\n"); !strings.Contains(row1, "hive · ⎇ main · th1") {
		t.Fatalf("expected dir and branch always in footer, got %q", row1)
	}
	if !strings.Contains(wide, "\033[31mctx 90%") {
		t.Errorf("expected red high context usage in %q", wide)
	}
	// Idle shortcuts live in the composer placeholder, not the footer.
	if row1, _, _ := strings.Cut(wide, "\n"); strings.Contains(wide, "/ commands") || strings.HasSuffix(withoutSGR(row1), " ") {
		t.Errorf("idle footer repeats placeholder hints or pads: %q", wide)
	}

	// Medium context (yellow) and low context (dim) and worktree/scratch/dir variants.
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(70)), Capacity: new(int64(100))}}})
	med := c.composerFooter(dialogue{provider: "codex", worktree: true, busy: "reject"}, info, orchestratorState{}, 0, 120)
	if !strings.Contains(med, "worktree") || !strings.Contains(med, "\033[33mctx 70%") {
		t.Fatalf("med footer = %q", med)
	}
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(20)), Capacity: new(int64(100))}}})
	low := c.composerFooter(dialogue{provider: "pi", scratch: true, busy: "reject"}, info, orchestratorState{}, 0, 120)
	if !strings.Contains(low, "scratch") || !strings.Contains(low, "\033[2mctx 20%") {
		t.Fatalf("low footer = %q", low)
	}
	narrow := c.composerFooter(dialogue{provider: "agy", dir: "/work/my-long-project-name", busy: "reject"}, statusSummary{}, orchestratorState{}, 0, 20)
	for row := range strings.SplitSeq(narrow, "\n") {
		if lineinput.VisibleWidth(row) > 20 {
			t.Fatalf("narrow footer row exceeded width: %d (%q)", lineinput.VisibleWidth(row), row)
		}
	}
	// Shift+Tab mode cycling for codex (auto + plan) and pi (no auto, no plan).
	cPlan := Client{ANSI: true, Capabilities: func(p string) agent.Capabilities { return agent.Capabilities{Plan: p == "codex"} }}
	dc := dialogue{provider: "codex"}
	cPlan.cycleMode(&dc) // default -> auto
	if dc.access.current() != policy.Auto {
		t.Fatalf("expected auto, got %+v", dc.access)
	}
	cPlan.cycleMode(&dc) // auto -> dangerous
	if !dc.access.dangerous {
		t.Fatalf("expected dangerous, got %+v", dc.access)
	}
	cPlan.cycleMode(&dc) // dangerous -> plan
	if !dc.access.plan || dc.access.dangerous {
		t.Fatalf("expected plan, got %+v", dc.access)
	}
	if got := cPlan.composerFooter(dc, statusSummary{}, orchestratorState{}, 0, 120); !strings.Contains(got, "plan mode on") {
		t.Fatalf("plan footer = %q", got)
	}
	cPlan.cycleMode(&dc) // plan -> default
	if dc.access.plan || dc.access.current() != policy.Default {
		t.Fatalf("expected default, got %+v", dc.access)
	}
	dp := dialogue{provider: "pi"}
	cPlan.cycleMode(&dp) // default -> dangerous (pi has no auto)
	if !dp.access.dangerous {
		t.Fatalf("pi expected dangerous, got %+v", dp.access)
	}
	cPlan.cycleMode(&dp) // dangerous -> default (pi has no plan)
	if dp.access.dangerous || dp.access.current() != policy.Default {
		t.Fatalf("pi expected default, got %+v", dp.access)
	}
	// Orchestration shows only its badge; the per-turn pick is in the turn summary.
	pinned := dialogue{provider: "claude", model: "opus", effort: policy.EffortHigh, busy: "reject"}
	orchOn := withoutSGR(c.composerFooter(pinned, statusSummary{}, orchestratorState{enabled: true, lastRole: "coding"}, 0, 120))
	if row1, _, _ := strings.Cut(orchOn, "\n"); row1 != "✦ orch:coding · effort:high" {
		t.Fatalf("orch footer = %q", orchOn)
	}
	if row1, _, _ := strings.Cut(withoutSGR(c.composerFooter(pinned, statusSummary{}, orchestratorState{enabled: true}, 0, 120)), "\n"); row1 != "✦ orch · effort:high" {
		t.Fatalf("orch footer without role = %q", row1)
	}
	if row1, _, _ := strings.Cut(withoutSGR(c.composerFooter(pinned, statusSummary{}, orchestratorState{}, 0, 120)), "\n"); row1 != "claude/opus · effort:high" {
		t.Fatalf("pinned footer = %q", row1)
	}

	// A 32-hex thread ID is shortened to 8 characters, also for a fork.
	hexID := "955caceabb9901c7a7a2d3c687598eee"
	for _, tc := range []struct {
		d    dialogue
		want string
	}{
		{dialogue{id: hexID, provider: "claude", busy: "reject"}, "claude · 955cacea"},
		{dialogue{id: hexID, fork: true, provider: "claude", busy: "reject"}, "claude · 955cacea fork"},
		{dialogue{id: strings.ToUpper(hexID), provider: "claude", busy: "reject"}, "claude · " + strings.ToUpper(hexID)},
		{dialogue{id: hexID + "0", provider: "claude", busy: "reject"}, "claude · " + hexID + "0"},
	} {
		if row1, _, _ := strings.Cut(withoutSGR(c.composerFooter(tc.d, statusSummary{}, orchestratorState{}, 0, 120)), "\n"); row1 != tc.want {
			t.Errorf("footer for %q = %q, want %q", tc.d.id, row1, tc.want)
		}
	}

	if got := truncateANSI("hello", 20); got != "hello" {
		t.Fatalf("got %q", got)
	}
	if got := truncateANSI("\033[32mhello world\033[0m", 5); got != "\033[32mhello\033[0m" {
		t.Fatalf("got %q", got)
	}
}

func TestEditorChromePlaceholderAndFooter(t *testing.T) {
	var out bytes.Buffer
	ed := &lineinput.Editor{
		Reader:      lineinput.New(strings.NewReader("hi\r"), &out),
		Out:         &out,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 40 },
		ANSI:        true,
		Chrome:      true,
		Placeholder: "依頼を入力してください（長いプレースホルダー文字列）",
		Footer:      func(w int) string { return "codex · main" },
	}
	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "hi" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), strings.Repeat("─", 40)) || !strings.Contains(out.String(), "codex · main") || !strings.Contains(out.String(), "依頼を入力") {
		t.Fatalf("missing composer chrome/footer/placeholder in %q", out.String())
	}

	// Non-ANSI chrome + placeholder.
	out.Reset()
	ed2 := &lineinput.Editor{
		Reader:      lineinput.New(strings.NewReader("\x04"), &out),
		Out:         &out,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 30 },
		ANSI:        false,
		Chrome:      true,
		Placeholder: "hint",
	}
	if _, err := ed2.Edit(context.Background(), "› "); err == nil {
		t.Fatal("expected EOF")
	}
	if !strings.Contains(out.String(), "hint") || !strings.Contains(out.String(), strings.Repeat("─", 30)) {
		t.Fatalf("missing plain chrome/placeholder: %q", out.String())
	}
}

func TestMidTurnSteerFollowStopAndRunningFooter(t *testing.T) {
	c := Client{ANSI: true}
	var info statusSummary
	info.observeStatus(nil)
	info.observeStatus(&usecase.ThreadStatus{
		Thread:   domain.Thread{ID: "t1", Active: "run-1"},
		CanSteer: true,
		Waiting:  2,
	})
	f1 := c.composerFooter(dialogue{id: "t1", provider: "codex", busy: "reject"}, info, orchestratorState{}, 0, 160)
	if !strings.Contains(f1, "● running (steer)") || !strings.Contains(f1, "queue 2") || !strings.Contains(f1, "/steer <msg>") {
		t.Fatalf("running steer footer = %q", f1)
	}
	info.canSteer = false
	f2 := c.composerFooter(dialogue{id: "t1", provider: "claude", busy: "reject"}, info, orchestratorState{}, 0, 160)
	if !strings.Contains(f2, "/queue add <msg>") {
		t.Fatalf("running non-steer footer = %q", f2)
	}
	// Too narrow for the hints: the status side is kept and truncated.
	if f3, _, _ := strings.Cut(c.composerFooter(dialogue{id: "t1", provider: "claude", busy: "reject"}, info, orchestratorState{}, 0, 40), "\n"); strings.Contains(f3, "/queue") || lineinput.VisibleWidth(f3) > 40 {
		t.Fatalf("narrow running footer = %q", f3)
	}

	var out, errOut bytes.Buffer
	var steeredRun, steeredText, stoppedRun, followedRun string
	active := ""
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			active = q.Submit.Key
			threadID := q.Submit.Thread
			if threadID == "" {
				threadID = q.Submit.Key
			}
			return host.Response{Accepted: &domain.Effect{Thread: threadID, Key: q.Submit.Key}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{
				Thread:   domain.Thread{ID: q.Thread, Project: "/repo", Active: active, Target: policy.Target{Provider: "codex"}},
				CanSteer: active != "",
				Waiting:  1,
			}}, nil
		case host.Steer:
			steeredRun, steeredText = q.Key, q.Submit.Text
			return host.Response{Steered: &host.SteerResult{Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
		case host.Enqueue:
			return host.Response{Enqueued: &usecase.EnqueueResult{Thread: q.Submit.Thread, Key: q.Submit.Key, Waiting: true}}, nil
		case host.Follow:
			followedRun = q.Key
			active = ""
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{Key: q.Key, Status: domain.Completed, Route: policy.Fresh, At: policy.Anchor{Thread: q.Thread, Target: policy.Target{Provider: "codex"}}, Reply: agent.Result{Text: "done"}},
			}}, nil
		case host.Stop:
			stoppedRun = q.Key
			active = ""
			return host.Response{}, nil
		}
		return host.Response{}, nil
	})
	script := strings.Join([]string{
		"/follow",
		"/bg start work",
		"/steer focus",
		"/queue add next step",
		"/follow",
		"/bg second job",
		"/stop",
		"/follow",
		"/exit",
	}, "\r") + "\r"
	client := Client{
		Projects:    fixtureProjects{},
		API:         api,
		ANSI:        true,
		Interactive: true,
		In:          strings.NewReader(script),
		Out:         &out,
		Err:         &errOut,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 120 },
	}
	in := lineinput.New(client.In, client.Err)
	if err := client.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}
	if steeredRun == "" || steeredText != "focus" {
		t.Fatalf("steer = (%q, %q), err=%q", steeredRun, steeredText, errOut.String())
	}
	if followedRun != steeredRun || stoppedRun == "" {
		t.Fatalf("follow=%q stop=%q steer=%q", followedRun, stoppedRun, steeredRun)
	}
	if !strings.Contains(errOut.String(), "Open a thread first") || !strings.Contains(errOut.String(), "No active run to follow") {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
}

func TestREPLCallsReloadHookAtIdleBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	var gotState ReloadState
	var called int
	c := Client{
		Projects:    fixtureProjects{},
		API:         fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) { return host.Response{}, nil }),
		Interactive: true,
		In:          strings.NewReader("/exit\n"),
		Out:         &out,
		Err:         &errOut,
		ReloadIfUpdated: func(s ReloadState) error {
			called++
			gotState = s
			return errors.New("reload simulated error")
		},
	}
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
		t.Fatal(err)
	}
	if called != 1 || gotState.Dir != "/repo" || gotState.Provider != "codex" || !strings.Contains(errOut.String(), "auto-reload failed") {
		t.Fatalf("called=%d state=%+v err=%q", called, gotState, errOut.String())
	}
}
