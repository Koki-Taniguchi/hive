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
	if got := out.String(); got != "[main] codex/chosen  待機  未送信 0 件\n権限  default\n" {
		t.Fatal(got)
	}
	selection.Head, selection.Epoch, selection.Project = 6, 2, testProject
	selection.Active, selection.Permission, selection.Plan, selection.CompactedThrough = "run", policy.Auto, true, "saved"
	selection.Workspace = domain.Workspace{Directory: "/checkout", Branch: "topic"}
	v := usecase.ThreadStatus{Thread: selection, CanSteer: true, Once: true, Waiting: 2, FinishedTools: 1}
	out.Reset()
	renderStatus(&out, &v, time.Time{})
	includes(t, out.String(), "実行中 request=run（追加指示可）  未送信 2 件（先頭のみ実行）", "履歴の圧縮位置  request=saved", "作業  実行中 0 件  終了 1 件", "進め方  plan（計画のみ）", "権限  auto", "作業先  /checkout  topic  会話 2  6ターン")
	v.RunningTools, v.FinishedTools, v.Paused = 1, 0, true
	v.CanSteer = false
	for reason, label := range map[string]string{"approval": "承認待ち", "input": "回答待ち"} {
		out.Reset()
		v.WaitingFor = reason
		renderStatus(&out, &v, time.Time{})
		includes(t, out.String(), "request=run（"+label+"）  未送信 2 件（保留中）", "作業  実行中 1 件  終了 0 件")
	}
}

func TestSnoozeHintNeedsStrictlyFutureAndKnownReset(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	for _, when := range []*time.Time{nil, new(now.Add(-time.Second)), &now, new(now.Add(time.Second))} {
		var out strings.Builder
		limit := &agent.StopLimit{Kind: agent.RateLimit, Windows: []agent.LimitWindow{{Name: "fast", ResetsAt: when}}}
		renderStatus(&out, &usecase.ThreadStatus{Limit: limit}, now)
		includes(t, out.String(), "直前の停止  使用量の上限", "fast  リセット")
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
		{false, false, "順次実行"}, {false, true, "先頭の1件だけ実行"}, {true, false, "保留中"}, {true, true, "保留中"},
	} {
		var out strings.Builder
		v := usecase.QueueView{Thread: "th", Paused: tc.paused, Once: tc.once}
		renderQueue(&out, &v)
		if out.String() != "[th] 未送信の依頼はありません  0 件\n" {
			t.Fatal(out.String())
		}
		out.Reset()
		v.Items = []usecase.Submit{{Key: "b", Text: "a\nb"}, {Key: "a", Text: "c\td"}}
		renderQueue(&out, &v)
		if out.String() != "[th] "+tc.want+"  2 件\n1. request=b  a\\nb\n2. request=a  c\\td\n" {
			t.Fatal(out.String())
		}
	}
}

func TestIdleThreadHasNoSectionOrLimit(t *testing.T) {
	var out strings.Builder
	now := time.Date(2026, 4, 2, 11, 2, 3, 0, time.Local)
	renderThreads(&out, []domain.Thread{{ID: "idle", Title: "task", Project: testProject, Updated: now, Target: policy.Target{Provider: "pi"}}})
	if out.String() != "idle  04-02 11:02  pi  0件  待機  task  /project\n" {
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
	want := "child  04-02 11:02  pi  3件  上限で停止 · snoozed " + later.Format(time.RFC3339) + "  ★ ↳ main  title  /project\nwork  04-02 11:02  pi  3件  実行中 request=current · settled  title  /project\n"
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
	want := "エージェントによる自動更新が有効です\n/project  メモ 3 件  rev=4\n[a] A\n  user  1970-01-01T00:00:00Z\n[b] B\n  ユーザーの依頼から自動保存  pi thread=th run=run  1970-01-01T00:00:00Z\n[c] legacy\n"
	if out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
	out.Reset()
	m.AutoSince = 0
	(Client{Out: &out}).render(host.Notes, host.Response{Memory: &m}, "")
	if strings.Contains(out.String(), "有効です") || !strings.Contains(out.String(), "メモ 3 件") {
		t.Fatal(out.String())
	}
}
