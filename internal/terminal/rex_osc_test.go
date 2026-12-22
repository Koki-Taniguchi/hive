package terminal

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestOSC7501FormatAndValidation(t *testing.T) {
	// Root working with progress and control-char sanitization.
	got := formatProgramStatus(statusWorking, "", "", "", "Build\x07\x1b[31m\nnow\t\u0085ok", 42)
	wantMsg := base64.StdEncoding.EncodeToString([]byte("Build [31m now ok"))
	want := "\x1b]7501;state=working:app=hive:progress=42:msg=" + wantMsg + "\x1b\\"
	if got != want {
		t.Fatalf("working = %q, want %q", got, want)
	}

	// Blocked with permission kind.
	got = formatProgramStatus(statusBlocked, "", blockKindPermission, "", "Approve shell", -1)
	want = "\x1b]7501;state=blocked:app=hive:kind=permission:msg=" + base64.StdEncoding.EncodeToString([]byte("Approve shell")) + "\x1b\\"
	if got != want {
		t.Fatalf("blocked = %q, want %q", got, want)
	}

	// Kind ignored on non-blocked state; out-of-range progress ignored.
	got = formatProgramStatus(statusDone, "", blockKindQuestion, "", "Finished", 101)
	want = "\x1b]7501;state=done:app=hive:msg=" + base64.StdEncoding.EncodeToString([]byte("Finished")) + "\x1b\\"
	if got != want {
		t.Fatalf("done = %q, want %q", got, want)
	}

	// Child record omits app (inherits from root) and encodes title.
	got = formatProgramStatus(statusWorking, "worker/1", "", "coding", "Editing", -1)
	want = "\x1b]7501;state=working:id=worker/1:title=" + base64.StdEncoding.EncodeToString([]byte("coding")) + ":msg=" + base64.StdEncoding.EncodeToString([]byte("Editing")) + "\x1b\\"
	if got != want {
		t.Fatalf("child = %q, want %q", got, want)
	}

	// Clear root and child omit app/msg.
	if got := formatProgramStatus(statusClear, "", "", "ignored", "ignored", 50); got != "\x1b]7501;state=clear\x1b\\" {
		t.Fatalf("clear root = %q", got)
	}
	if got := formatProgramStatus(statusClear, "worker", "", "", "", -1); got != "\x1b]7501;state=clear:id=worker\x1b\\" {
		t.Fatalf("clear child = %q", got)
	}

	// Invalid states and ids return empty string.
	if got := formatProgramStatus("bogus", "", "", "", "", -1); got != "" {
		t.Fatalf("invalid state = %q", got)
	}
	for _, badID := range []string{
		"bad space",
		"bad:colon",
		"/leading",
		"trailing/",
		"a//b",
		"a/b/c/d/e/f/g/h/i",
		strings.Repeat("a", 33),
		strings.Repeat("a", 30) + "/" + strings.Repeat("b", 30) + "/" + strings.Repeat("c", 30) + "/" + strings.Repeat("d", 30) + "/" + strings.Repeat("e", 10),
	} {
		if oscValidID(badID) {
			t.Fatalf("expected invalid id %q", badID)
		}
		if got := formatProgramStatus(statusWorking, badID, "", "", "x", -1); got != "" {
			t.Fatalf("expected empty output for bad id %q, got %q", badID, got)
		}
	}

	// Truncation respects UTF-8 rune boundaries.
	longJP := strings.Repeat("あ", 100) // 300 bytes
	sanitized := oscSanitizeText(longJP, 10)
	if len(sanitized) > 10 || sanitized != "あああ" {
		t.Fatalf("sanitized UTF-8 = %q (len %d)", sanitized, len(sanitized))
	}

	// emitProgramStatus respects ansi and nil writer.
	var buf bytes.Buffer
	emitProgramStatus(&buf, false, statusIdle, "", "", "", "", -1)
	emitProgramStatus(nil, true, statusIdle, "", "", "", "", -1)
	if buf.Len() != 0 {
		t.Fatalf("unexpected output when disabled: %q", buf.String())
	}
	emitProgramStatus(&buf, true, statusIdle, "", "", "", "", -1)
	if buf.String() != "\x1b]7501;state=idle:app=hive\x1b\\" {
		t.Fatalf("emit idle = %q", buf.String())
	}
}

func TestSyncWorkerProgramStatus(t *testing.T) {
	var buf bytes.Buffer
	last := map[int]string{}
	syncWorkerProgramStatus(&buf, false, nil, last)
	syncWorkerProgramStatus(&buf, true, nil, last)
	if buf.Len() != 0 {
		t.Fatalf("unexpected output: %q", buf.String())
	}

	tr := newWorkerTracker(func() time.Time { return time.Unix(100, 0) })
	tr.observe(activity.Event{Item: activity.Item{Number: 10, Kind: activity.Delegate, State: activity.Running}, Input: "[coding] implement feature"})
	syncWorkerProgramStatus(&buf, true, tr, last)
	first := buf.String()
	if !strings.Contains(first, "state=working:id=worker/1:") {
		t.Fatalf("expected worker/1 working, got %q", first)
	}
	// Deduplicated repeat produces no extra write.
	syncWorkerProgramStatus(&buf, true, tr, last)
	if buf.String() != first {
		t.Fatalf("expected deduplication, got extra %q", buf.String()[len(first):])
	}

	// Completed and Failed worker states.
	tr.observe(activity.Event{Item: activity.Item{Number: 10, Kind: activity.Delegate, State: activity.Completed}})
	tr.observe(activity.Event{Item: activity.Item{Number: 11, Kind: activity.Delegate, State: activity.Failed}, Input: "[review] audit"})
	syncWorkerProgramStatus(&buf, true, tr, last)
	out := buf.String()
	if !strings.Contains(out, "state=done:id=worker/1:") || !strings.Contains(out, "state=error:id=worker/2:") {
		t.Fatalf("expected done and error child records, got %q", out)
	}
}

func TestOSC7577SpecVectorsAndValidation(t *testing.T) {
	const token = "dummy-token-replace-me"
	ts := time.Unix(1795543200, 0)

	// Official spec example 1: nvim with argv.
	got := formatProgramResume(74877, ts, token, []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"}, "")
	want := "\x1b]7577;pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b\x1b\\"
	if got != want {
		t.Fatalf("nvim vector:\ngot  %q\nwant %q", got, want)
	}

	// Official spec example 2: clear=1.
	got = formatProgramResumeClear(74877, ts, token)
	want = "\x1b]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\x1b\\"
	if got != want {
		t.Fatalf("clear vector:\ngot  %q\nwant %q", got, want)
	}

	// Official spec example 3: lazygit with cwd.
	got = formatProgramResume(74877, ts, token, []string{"lazygit"}, "/home/user/src/project")
	want = "\x1b]7577;pid=74877:time=1795543200:argv=bGF6eWdpdA==:cwd=L2hvbWUvdXNlci9zcmMvcHJvamVjdA==:mac=35cb909805c380336efd3689a125acc774a9dec8422a1d21492ebec06ca758e1\x1b\\"
	if got != want {
		t.Fatalf("lazygit vector:\ngot  %q\nwant %q", got, want)
	}

	// Absolute program path is allowed.
	if got := formatProgramResume(74877, ts, token, []string{"/opt/homebrew/bin/hive"}, ""); got == "" {
		t.Fatal("expected absolute program path to be accepted")
	}

	// Reject invalid inputs.
	badCases := []struct {
		name  string
		pid   int
		now   time.Time
		token string
		argv  []string
		cwd   string
	}{
		{"no token", 10, ts, "", []string{"hive"}, ""},
		{"bad pid", 0, ts, token, []string{"hive"}, ""},
		{"bad time", 10, time.Unix(0, 0), token, []string{"hive"}, ""},
		{"empty argv", 10, ts, token, nil, ""},
		{"relative prog", 10, ts, token, []string{"./hive"}, ""},
		{"dash prog", 10, ts, token, []string{"-hive"}, ""},
		{"ctrl in arg", 10, ts, token, []string{"hive", "a\nb"}, ""},
		{"invalid utf8", 10, ts, token, []string{"hive", string([]byte{0xff})}, ""},
		{"relative cwd", 10, ts, token, []string{"hive"}, "project"},
		{"ctrl in cwd", 10, ts, token, []string{"hive"}, "/tmp/\x07x"},
		{"oversized", 10, ts, token, []string{"hive", strings.Repeat("x", 2000)}, ""},
	}
	for _, tc := range badCases {
		if got := formatProgramResume(tc.pid, tc.now, tc.token, tc.argv, tc.cwd); got != "" {
			t.Fatalf("%s: expected empty sequence, got %q", tc.name, got)
		}
	}
	if formatProgramResumeClear(0, ts, token) != "" || formatProgramResumeClear(10, time.Unix(0, 0), token) != "" || formatProgramResumeClear(10, ts, "") != "" {
		t.Fatal("expected empty clear sequence for invalid inputs")
	}
}

func TestResumeReporterLifecycle(t *testing.T) {
	var buf bytes.Buffer
	now := func() time.Time { return time.Unix(1795543200, 0) }
	r := newResumeReporter(&buf, true, "dummy-token-replace-me", 42, "", now)

	// Fresh idle dialogue reports bare hive with cwd.
	d := dialogue{dir: "/repo/app"}
	r.report(d, true)
	first := buf.String()
	if !strings.HasPrefix(first, "\x1b]7577;pid=42:time=1795543200:argv=") || !strings.Contains(first, ":cwd=") {
		t.Fatalf("unexpected initial resume report: %q", first)
	}
	// Duplicate report is skipped.
	r.report(d, true)
	if buf.String() != first {
		t.Fatalf("expected dedup, got %q", buf.String()[len(first):])
	}

	// Admitted thread with --no-orch and plan mode updates report.
	d.id = "abc123def456"
	d.access = permissionChoice{plan: true}
	buf.Reset()
	r.report(d, false)
	if !strings.Contains(buf.String(), base64.StdEncoding.EncodeToString([]byte("--resume"))) ||
		!strings.Contains(buf.String(), base64.StdEncoding.EncodeToString([]byte("abc123def456"))) ||
		!strings.Contains(buf.String(), base64.StdEncoding.EncodeToString([]byte("--no-orch"))) ||
		!strings.Contains(buf.String(), base64.StdEncoding.EncodeToString([]byte("plan"))) {
		t.Fatalf("unexpected thread resume report: %q", buf.String())
	}

	// Explicit saved permission (non-dangerous, non-default) is preserved.
	d.access = permissionChoice{saved: policy.WorkspaceWrite}
	buf.Reset()
	r.report(d, true)
	if !strings.Contains(buf.String(), base64.StdEncoding.EncodeToString([]byte(string(policy.WorkspaceWrite)))) {
		t.Fatalf("expected workspace-write permission in resume report: %q", buf.String())
	}

	// Relative cwd is omitted rather than failing.
	d.dir = "relative/dir"
	buf.Reset()
	r.report(d, true)
	if strings.Contains(buf.String(), ":cwd=") {
		t.Fatalf("relative cwd should be omitted: %q", buf.String())
	}

	// Unassigned scratch clears prior record.
	buf.Reset()
	r.report(dialogue{scratch: true}, true)
	if !strings.Contains(buf.String(), ":clear=1:mac=") {
		t.Fatalf("expected clear on scratch, got %q", buf.String())
	}

	// Clear after already cleared is a no-op.
	buf.Reset()
	r.clear()
	if buf.Len() != 0 {
		t.Fatalf("expected no-op clear, got %q", buf.String())
	}

	// Oversized command clears prior record per spec.
	r.report(dialogue{id: "t1", dir: "/repo"}, true)
	buf.Reset()
	r.report(dialogue{id: strings.Repeat("a", 2000), dir: "/repo"}, true)
	if !strings.Contains(buf.String(), ":clear=1:mac=") {
		t.Fatalf("expected clear on oversized command, got %q", buf.String())
	}

	// Inactive reporter does nothing.
	var inactiveBuf bytes.Buffer
	inactive := newResumeReporter(&inactiveBuf, false, "tok", 1, "hive", nil)
	inactive.report(dialogue{id: "t1"}, true)
	inactive.clear()
	if inactiveBuf.Len() != 0 {
		t.Fatalf("inactive reporter wrote %q", inactiveBuf.String())
	}
}

func TestBusyOutputPassesThroughRexOSC(t *testing.T) {
	var dst bytes.Buffer
	panel := &busyComposer{restore: func() {}}
	bo := &busyOutput{panel: panel, dst: &dst}
	for _, seq := range []string{
		"\033]0;title\007",
		"\033]9;notify\007",
		"\033]7501;state=working:app=hive\033\\",
		"\033]7577;pid=1:time=1:clear=1:mac=00\033\\",
	} {
		if _, err := bo.Write([]byte(seq)); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(dst.String(), "\033]7501;") || !strings.Contains(dst.String(), "\033]7577;") || !strings.Contains(dst.String(), "\033]9;") {
		t.Fatalf("expected OSC sequences to pass through immediately, got %q", dst.String())
	}
}

func TestCallEmitsOSC7501StatusLifecycle(t *testing.T) {
	var out, errOut lockedBuffer
	api := fakeAPI(func(ctx context.Context, q host.Request, ev host.Events) (host.Response, error) {
		if ev.Activity != nil {
			ev.Activity(activity.Event{
				Tool:   "update_steps",
				Delta:  true,
				Output: activity.EncodeSteps([]activity.Step{{Title: "Implement", Status: activity.StepInProgress}, {Title: "Test", Status: activity.StepPending}}),
			})
			ev.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Delegate, State: activity.Running}, Input: "[coding] write code"})
			ev.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Delegate, State: activity.Completed}})
		}
		if ev.Confirm != nil {
			ev.Confirm(ctx, agent.Approval{Action: "bash"})
		}
		if ev.Input != nil {
			ev.Input(ctx, agent.Question{Header: "Confirm", Text: "Deploy now?"})
		}
		if ev.Text != nil {
			ev.Text("All set.")
		}
		return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
			Key:    "k1",
			Status: domain.Completed,
			At:     policy.Anchor{Thread: "t1"},
			Reply:  agent.Result{Text: "All set."},
		}}}, nil
	})
	c := Client{API: api, Out: &out, Err: &errOut, ANSI: true, Interactive: true}
	req := host.Request{Op: host.Send, Thread: "t1", Submit: usecase.Submit{Thread: "t1", Key: "k1", Text: "hi"}}
	events := &host.Events{
		Confirm: func(context.Context, agent.Approval) agent.Decision { return agent.Decision{Allow: true} },
		Input:   func(context.Context, agent.Question) []string { return []string{"yes"} },
	}
	if _, err := c.call(context.Background(), req, false, events); err != nil {
		t.Fatal(err)
	}
	got := errOut.String()
	for _, want := range []string{
		"\x1b]7501;state=working:app=hive:",
		"progress=0:",
		"state=working:id=worker/1:",
		"state=done:id=worker/1:",
		"state=blocked:app=hive:kind=permission:",
		"state=blocked:app=hive:kind=question:",
		"\x1b]7501;state=clear:id=worker\x1b\\",
		"state=done:app=hive:msg=" + base64.StdEncoding.EncodeToString([]byte("Turn completed")),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing OSC 7501 sequence %q in %q", want, got)
		}
	}

	// Failed turn emits state=error.
	errOut.buf.Reset()
	c.API = fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{}, errors.New("boom")
	})
	if _, err := c.call(context.Background(), req, false, nil); err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(errOut.String(), "state=error:app=hive:msg="+base64.StdEncoding.EncodeToString([]byte("boom"))) {
		t.Fatalf("expected error OSC 7501, got %q", errOut.String())
	}
}

func TestREPLResumeReportAndSignalClearSemantics(t *testing.T) {
	// Clean /exit clears both OSC 7577 and OSC 7501.
	var out, errOut bytes.Buffer
	api := fakeAPI(func(ctx context.Context, q host.Request, ev host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{}, nil
		case host.Send:
			if ev.Started != nil {
				ev.Started("thr001", "k1")
			}
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
				Key:    q.Submit.Key,
				Status: domain.Completed,
				At:     policy.Anchor{Thread: "thr001", Project: "/repo"},
				Reply:  agent.Result{Text: "ok"},
			}}}, nil
		default:
			return host.Response{}, nil
		}
	})
	c := Client{
		API:         api,
		Out:         &out,
		Err:         &errOut,
		ANSI:        true,
		Interactive: true,
		ResumeToken: "dummy-token-replace-me",
		ResumePID:   999,
		ResumeBin:   "hive",
		now:         func() time.Time { return time.Unix(1795543200, 0) },
	}
	in := &scriptReader{lines: []string{"hello", "/exit"}}
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "\x1b]7577;pid=999:") {
		t.Fatalf("expected OSC 7577 resume report, got %q", got)
	}
	if !strings.Contains(got, base64.StdEncoding.EncodeToString([]byte("thr001"))) {
		t.Fatalf("expected thread ID in OSC 7577 report, got %q", got)
	}
	if !strings.Contains(got, ":clear=1:mac=") {
		t.Fatalf("expected OSC 7577 clear on /exit, got %q", got)
	}
	if !strings.Contains(got, "\x1b]7501;state=clear\x1b\\") {
		t.Fatalf("expected OSC 7501 clear on /exit, got %q", got)
	}

	// Context cancellation (SIGTERM) must NOT clear OSC 7577.
	out.Reset()
	errOut.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancelOnRead := &cancelReader{cancel: cancel}
	if err := c.repl(ctx, launch{dir: "/repo", provider: "codex"}, cancelOnRead); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if strings.Contains(out.String(), ":clear=1:mac=") {
		t.Fatalf("SIGTERM/context cancel must not send OSC 7577 clear: %q", out.String())
	}
}

type scriptReader struct {
	lines []string
	i     int
}

func (r *scriptReader) ReadLine(ctx context.Context) (string, error) {
	if r.i >= len(r.lines) {
		return "", errors.New("unexpected read")
	}
	line := r.lines[r.i]
	r.i++
	return line, nil
}

type cancelReader struct {
	cancel context.CancelFunc
}

func (r *cancelReader) ReadLine(ctx context.Context) (string, error) {
	r.cancel()
	return "", ctx.Err()
}
