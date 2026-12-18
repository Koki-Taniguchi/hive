package terminal

import (
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func includes(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in %q", part, got)
		}
	}
}

func TestStatusDescribesOneThreadAndOnlyApplicableActions(t *testing.T) {
	var out strings.Builder
	selection := domain.Thread{ID: "main", Target: policy.Target{Provider: "codex", Model: "chosen"}}
	renderStatus(&out, &usecase.ThreadStatus{Thread: selection}, time.Time{})
	if got := out.String(); got != "[main] codex/chosen  idle  queued 0\nPermission  default\n" {
		t.Fatal(got)
	}
	selection.Head, selection.Epoch, selection.Project = 6, 2, testProject
	selection.Active, selection.Permission, selection.Plan, selection.CompactedThrough = "run", policy.Auto, true, "saved"
	selection.Workspace = domain.Workspace{Directory: "/checkout", Branch: "topic"}
	v := usecase.ThreadStatus{Thread: selection, CanSteer: true, Once: true, Waiting: 2, FinishedTools: 1}
	out.Reset()
	renderStatus(&out, &v, time.Time{})
	includes(t, out.String(), "running request=run (steerable)  queued 2 (next only)", "Compacted through  request=saved", "Tools       running 0  finished 1", "Mode        plan", "Permission  auto", "Workspace   /checkout  topic  session 2  6 turns")
	v.RunningTools, v.FinishedTools, v.Paused = 1, 0, true
	v.CanSteer = false
	for reason, label := range map[string]string{"approval": "waiting for approval", "input": "waiting for input"} {
		out.Reset()
		v.WaitingFor = reason
		renderStatus(&out, &v, time.Time{})
		includes(t, out.String(), "request=run ("+label+")  queued 2 (paused)", "Tools       running 1  finished 0")
	}
}

func TestSnoozeHintNeedsStrictlyFutureAndKnownReset(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	for _, when := range []*time.Time{nil, new(now.Add(-time.Second)), &now, new(now.Add(time.Second))} {
		var out strings.Builder
		limit := &agent.StopLimit{Kind: agent.RateLimit, Windows: []agent.LimitWindow{{Name: "fast", ResetsAt: when}}}
		renderStatus(&out, &usecase.ThreadStatus{Limit: limit}, now)
		includes(t, out.String(), "Last stop  usage limit reached", "fast  resets")
		if strings.Contains(out.String(), "/snooze reset") != (when != nil && when.Unix() == 101) {
			t.Fatal(when, out.String())
		}
	}
}

func TestQueueShowsOneDecisionAndTheActualRequestOrder(t *testing.T) {
	for _, tc := range []struct {
		paused, once bool
		want         string
	}{
		{false, false, "active"}, {false, true, "running head only"}, {true, false, "paused"}, {true, true, "paused"},
	} {
		var out strings.Builder
		v := usecase.QueueView{Thread: "th", Paused: tc.paused, Once: tc.once}
		renderQueue(&out, &v)
		if out.String() != "[th] queue is empty  (0)\n" {
			t.Fatal(out.String())
		}
		out.Reset()
		v.Items = []usecase.Submit{{Key: "b", Text: "a\nb"}, {Key: "a", Text: "c\td"}}
		renderQueue(&out, &v)
		if out.String() != "[th] "+tc.want+"  (2)\n1. request=b  a\\nb\n2. request=a  c\\td\n" {
			t.Fatal(out.String())
		}
	}
}

func TestIdleThreadHasNoSectionOrLimit(t *testing.T) {
	var out strings.Builder
	now := time.Date(2026, 4, 2, 11, 2, 3, 0, time.Local)
	renderThreads(&out, []domain.Thread{{ID: "idle", Title: "task", Project: testProject, Updated: now, Target: policy.Target{Provider: "pi"}}})
	if out.String() != "idle  04-02 11:02  pi  0  idle  task  /project\n" {
		t.Fatal(out.String())
	}
}

func TestListPreservesPinParentAndStopCause(t *testing.T) {
	var out strings.Builder
	now := time.Date(2026, 4, 2, 11, 2, 3, 0, time.Local)
	later := now.Add(time.Hour)
	th := domain.Thread{ID: "child", Parent: "main", Title: "title", DelegatedBy: "run", Project: testProject, Updated: now, Head: 3, Target: policy.Target{Provider: "pi"}, LimitedBy: "stop"}
	th.Layout.Position = catalog.Position{Pinned: true, Section: catalog.Snoozed, Until: later}
	active := th
	active.ID, active.Active, active.LimitedBy, active.DelegatedBy = "work", "current", "", ""
	active.Layout.Position = catalog.Position{Section: catalog.Settled}
	renderThreads(&out, []domain.Thread{th, active})
	want := "child  04-02 11:02  pi  3  rate-limited · snoozed " + later.Format(time.RFC3339) + "  ★ ↳ main  title  /project\nwork  04-02 11:02  pi  3  running request=current · settled  title  /project\n"
	if out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
}

func TestNotesShowWhoSavedEachValueAndHow(t *testing.T) {
	at := time.Unix(0, 0).UTC()
	var out strings.Builder
	m := domain.Memory{Project: testProject, Revision: 4, AutoSince: 1, Notes: map[string]string{"c": "legacy", "a": "A", "b": "B"}, Authors: map[string]domain.Author{
		"a": {At: at},
		"b": {Provider: "pi", Thread: "th", Run: "run", FromPrompt: true, At: at},
	}}
	renderNotes(&out, &m)
	want := "Auto-memory is enabled\n/project  3 notes  rev=4\n[a] A\n  user  1970-01-01T00:00:00Z\n[b] B\n  auto-saved from prompt  pi thread=th run=run  1970-01-01T00:00:00Z\n[c] legacy\n"
	if out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
	out.Reset()
	m.AutoSince = 0
	(Client{Out: &out}).render(host.Notes, host.Response{Memory: &m}, "")
	if strings.Contains(out.String(), "Auto-memory") || !strings.Contains(out.String(), "3 notes") {
		t.Fatal(out.String())
	}
}
