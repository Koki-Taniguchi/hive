package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func displayedTurn() domain.Turn {
	return domain.Turn{
		At:     policy.Anchor{Thread: "current", Epoch: 1, Target: policy.Target{Provider: "pi"}},
		Status: domain.Completed, Route: policy.Fresh, Key: "run", Prompt: "request",
		Reply: agent.Result{Text: "途中\n回答", FinalOffset: len("途中\n")},
	}
}

func TestRenderTurnSeparatesDiagnosticsAndDoesNotRepeatStream(t *testing.T) {
	for _, tc := range []struct{ name, mode, streamed, text, want string }{
		{"no stream", "", "", "途中\n回答", "途中\n回答\n"},
		{"identical", "", "途中\n回答", "途中\n回答", ""},
		{"corrected", "", "途中", "確定\x1b", "[Final response]\n確定�\n"},
		{"missing reply", "", "途中", "", ""},
		{"last message", "final", "", "途中\n回答", "回答\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr strings.Builder
			turn := displayedTurn()
			turn.Reply.Text = tc.text
			c := Client{Out: &out, Err: &stderr, Activity: tc.mode}
			c.renderTurn(&usecase.Outcome{Turn: turn}, tc.streamed)
			if out.String() != tc.want || stderr.String() != "[current] completed  pi  fresh  request=run\n" {
				t.Fatalf("stdout %q stderr %q", out.String(), stderr.String())
			}
		})
	}
}

func TestRenderTurnExplainsRecoveryAndSkippedWrites(t *testing.T) {
	var out, stderr strings.Builder
	c := Client{Out: &out, Err: &stderr, Activity: "final"}
	turn := displayedTurn()
	turn.Status, turn.Failure = domain.Failed, "stopped"
	turn.Plan, turn.At.Permission = true, policy.Auto
	turn.Omitted, turn.SettingsWarning, turn.ToolWarning = 2, true, "not connected"
	turn.MemorySkipped, turn.CaptureError = true, "unavailable"
	c.renderTurn(&usecase.Outcome{Turn: turn, Replayed: true}, "")
	if out.String() != "途中\n回答\n" {
		t.Fatal(out.String())
	}
	includes(t, stderr.String(), "[current] failed plan auto (replay)  pi  fresh  request=run\n",
		"Omitted 2 prior turns", "userdata/settings.json", "MCP not connected",
		"note limit reached", "Checkpoint failed unavailable", "stopped\n")
	if strings.Contains(stderr.String(), "Saved memory") {
		t.Fatal(stderr.String())
	}

	stderr.Reset()
	turn = displayedTurn()
	turn.Omitted, turn.Excerpt, turn.MemoryNote = 1, true, "preference\nname"
	c.renderTurn(&usecase.Outcome{Turn: turn}, "")
	includes(t, stderr.String(), "Excerpted prior turns for handoff (1 omitted)", "Saved memory  preference\\nname  view with /memory")
	if strings.Contains(stderr.String(), "Omitted") {
		t.Fatal(stderr.String())
	}
}

func TestTimelinePreservesSourcesEpochsAndImportedTurns(t *testing.T) {
	var out strings.Builder
	seed := displayedTurn()
	first := domain.Turn{Route: policy.Imported, Key: "first", At: policy.Anchor{Thread: "parent", Epoch: 1, Target: policy.Target{Provider: "codex"}}}
	second := first
	second.Key, second.Prompt, second.Reply.Text = "second", "hello", "world"
	seed.Plan = true
	seed.Steers = []domain.Steer{{Key: "extra", Delivery: agent.Accepted, Text: "a\nb"}}
	next := seed
	next.At.Epoch, next.Plan, next.Steers, next.Status, next.Key = 2, false, nil, domain.Failed, "fail"
	next.CaptureError, next.Failure = "miss", "cancelled"
	v := usecase.Timeline{Thread: domain.Thread{ID: "current", Epoch: 3, Title: "task", Project: testProject, Target: seed.At.Target, Parent: "parent", Prefix: "second",
		Import:    domain.ImportState{Provider: "codex", Read: 5, Omitted: 3},
		Workspace: domain.Workspace{Directory: "/dir", Branch: "topic"}},
		Turns: []domain.Turn{first, second, seed, next}}
	(Client{Out: &out, Activity: "final"}).renderTimeline(host.Context, &v, nil)
	want := `[current] task  pi  /dir
Imported 2 turns from codex (3 omitted)
parent=parent  prefix=second
branch=topic  project=/project
--- Handoff from parent ---
--- Session 1 ---
[Imported codex / first]
[Imported codex / second]
› hello
world
--- Session 1 ---
› request
[pi plan / completed / run]
  ↳ steer extra [accepted] a\nb
回答
--- Session 2 ---
› request
[pi / failed / fail]
途中
回答
Checkpoint failed miss
cancelled
--- Session 3 (no turns yet) ---
`
	if out.String() != want {
		t.Fatalf("timeline\n%s\nwant\n%s", out.String(), want)
	}
}

func TestTimelineOnlyShowsExistingLineageAndWorkspaceFields(t *testing.T) {
	for _, tc := range []struct{ parent, prefix, want string }{
		{"", "", ""},
		{"a", "", "parent=a  prefix=\n"},
		{"", "b", "parent=  prefix=b\n"},
		{"a", "b", "parent=a  prefix=b\n"},
	} {
		v := usecase.Timeline{Thread: domain.Thread{ID: "current", Title: "Title", Target: policy.Target{Provider: "pi"}, Project: testProject, Epoch: 1, Parent: tc.parent, Prefix: tc.prefix}}
		var out strings.Builder
		(Client{Out: &out}).renderTimeline(host.Context, &v, nil)
		want := "[current] Title  pi  /project\n" + tc.want + "--- Session 1 (no turns yet) ---\n"
		if out.String() != want {
			t.Fatal(tc, out.String())
		}
	}
}

func TestTimelineCountsPastActivityOnlyInFullHistory(t *testing.T) {
	first := displayedTurn()
	first.At.Thread = "parent"
	first.Reply.Activity = activity.Log{Items: []activity.Item{{Kind: activity.Command, State: activity.Completed, Number: 1}}}
	unscoped := displayedTurn()
	unscoped.At.Thread = ""
	current := displayedTurn()
	v := usecase.Timeline{Thread: domain.Thread{ID: "current", Epoch: 1}, Turns: []domain.Turn{first, unscoped, current}}
	for _, op := range []host.Op{host.Show, host.Context} {
		var out strings.Builder
		(Client{Out: &out}).renderTimeline(op, &v, nil)
		got := out.String()
		if strings.Count(got, "--- Handoff from ") != 1 || !strings.Contains(got, "--- Handoff from parent ---") || strings.Contains(got, "  1 tool calls\n") != (op == host.Show) {
			t.Error(op, got)
		}
	}
}

func TestTimelineUsesCurrentIdentityToDecidePendingMarker(t *testing.T) {
	turn := displayedTurn()
	for _, tc := range []struct {
		name           string
		op             host.Op
		source, active string
		pending        *domain.Turn
		marker         string
	}{
		{"own", host.Context, "current", "", nil, ""},
		{"ancestor only", host.Context, "other", "", nil, "--- Session 1 (no turns yet) ---\n"},
		{"context", host.Context, "other", "busy", nil, "Running request=busy (check progress in originating terminal)\n"},
		{"receiving", host.Context, "other", "busy", &turn, ""},
		{"history", host.Show, "other", "busy", nil, "--- Session 1 (no turns yet) ---\n"},
		{"history active", host.Show, "current", "busy", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			past := turn
			past.At.Thread = tc.source
			th := domain.Thread{ID: "current", Epoch: 1, Parent: "owner", DelegatedBy: "delegation", Active: tc.active}
			(Client{Out: &out}).renderTimeline(tc.op, &usecase.Timeline{Thread: th, Turns: []domain.Turn{past}}, tc.pending)
			got := out.String()
			includes(t, got, "Delegated by owner  run=delegation", "途中\n回答")
			if strings.Contains(got, "parent=") || !strings.HasSuffix(got, "回答\n"+tc.marker) {
				t.Fatal(got)
			}
		})
	}
}
