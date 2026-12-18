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
		{"corrected", "", "途中", "確定\x1b", "[確定した応答]\n確定�\n"},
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
	includes(t, stderr.String(), "[current] failed plan auto (再送)  pi  fresh  request=run\n",
		"引き継ぎで省略したターン 2 件", "userdata/settings.json", "MCP not connected",
		"メモの上限", "チェックポイント取得失敗 unavailable", "stopped\n")
	if strings.Contains(stderr.String(), "メモを保存") {
		t.Fatal(stderr.String())
	}

	stderr.Reset()
	turn = displayedTurn()
	turn.Omitted, turn.Excerpt, turn.MemoryNote = 1, true, "preference\nname"
	c.renderTurn(&usecase.Outcome{Turn: turn}, "")
	includes(t, stderr.String(), "抜粋を使用しました（全文を省いたターン 1 件）", "メモを保存  preference\\nname  /memory")
	if strings.Contains(stderr.String(), "引き継ぎで省略") {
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
codex から 2 件取り込み（省略 3 件）
parent=parent  prefix=second
branch=topic  project=/project
--- 引き継ぎ元 parent ---
--- 会話 1 ---
[取り込み codex / first]
[取り込み codex / second]
› hello
world
--- 会話 1 ---
› request
[pi plan / completed / run]
  ↳ 追加指示 extra [accepted] a\nb
回答
--- 会話 2 ---
› request
[pi / failed / fail]
途中
回答
チェックポイント取得失敗 miss
cancelled
--- 会話 3（未送信）---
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
		want := "[current] Title  pi  /project\n" + tc.want + "--- 会話 1（未送信）---\n"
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
		if strings.Count(got, "--- 引き継ぎ元 ") != 1 || !strings.Contains(got, "--- 引き継ぎ元 parent ---") || strings.Contains(got, "  作業 1 件\n") != (op == host.Show) {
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
		{"ancestor only", host.Context, "other", "", nil, "--- 会話 1（未送信）---\n"},
		{"context", host.Context, "other", "busy", nil, "実行中 request=busy  実行元の端末で進捗を確認してください\n"},
		{"receiving", host.Context, "other", "busy", &turn, ""},
		{"history", host.Show, "other", "busy", nil, "--- 会話 1（未送信）---\n"},
		{"history active", host.Show, "current", "busy", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			past := turn
			past.At.Thread = tc.source
			th := domain.Thread{ID: "current", Epoch: 1, Parent: "owner", DelegatedBy: "delegation", Active: tc.active}
			(Client{Out: &out}).renderTimeline(tc.op, &usecase.Timeline{Thread: th, Turns: []domain.Turn{past}}, tc.pending)
			got := out.String()
			includes(t, got, "委任元 owner  実行ID delegation", "途中\n回答")
			if strings.Contains(got, "parent=") || !strings.HasSuffix(got, "回答\n"+tc.marker) {
				t.Fatal(got)
			}
		})
	}
}
