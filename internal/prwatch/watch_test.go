package prwatch

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func newWatch() Watch {
	return Watch{
		ID: "w1", ThreadID: "t1", Project: "p", Active: true, SelfAuthor: "hive-bot",
		Ref: PRRef{Host: "github.com", Owner: "o", Repo: "r", Number: 1}, CreatedAt: t0,
	}
}

func open(head string, checks ...Check) Snapshot {
	return Snapshot{State: StateOpen, HeadSHA: head, Checks: checks, MergeQueue: MergeQueueNone}
}

func kinds(events []Event) []TriggerKind {
	var out []TriggerKind
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

// step evaluates snap after a baseline read of prev.
func step(t *testing.T, prev, snap Snapshot) (Watch, []Event, bool, string) {
	t.Helper()
	w, events, wake, reason := Evaluate(newWatch(), prev, false, t0)
	if events != nil || wake || reason != "" || !w.Active {
		t.Fatal("baseline", events, wake, reason)
	}
	return Evaluate(w, snap, false, t0.Add(DefaultPollInterval))
}

func TestCanWatch(t *testing.T) {
	if CanWatch(false) != nil || CanWatch(true) != ErrSubagent {
		t.Error("SUB-06")
	}
}

func TestWatchValidate(t *testing.T) {
	if err := newWatch().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Watch){
		"PR watch requires an ID":         func(w *Watch) { w.ID = "" },
		"PR watch requires an ID and":     func(w *Watch) { w.ThreadID = "" },
		"PR watch requires a host":        func(w *Watch) { w.Ref.Host = "" },
		"PR watch requires a host, an":    func(w *Watch) { w.Ref.Owner = "" },
		"PR watch requires a host, an ow": func(w *Watch) { w.Ref.Repo = "" },
		"PR watch requires a host, an o":  func(w *Watch) { w.Ref.Number = 0 },
		"PR watch counters":               func(w *Watch) { w.CommentOnlyWakes = -1 },
		"PR watch counters must":          func(w *Watch) { w.ReadFailures = -1 },
	}
	for want, edit := range bad {
		w := newWatch()
		edit(&w)
		if err := w.Validate(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

func TestBaselineMarksCommentsSeenWithoutWaking(t *testing.T) {
	snap := open("a", Check{Name: "ci", State: CheckFailure, Required: true})
	snap.HasConflicts, snap.MergeQueue = true, MergeQueueEjected
	snap.Comments = []Comment{{ID: "c1", Author: "alice", Body: "old"}, {ID: "c2", Author: "hive-bot"}}
	w := newWatch()
	w.SeenCommentIDs = []string{"c0"}
	w.ReadFailures = 3
	next, events, wake, reason := Evaluate(w, snap, false, t0)
	if events != nil || wake || reason != "" || !next.Active || next.StopReason != "" {
		t.Fatal(events, wake, reason)
	}
	if !slices.Equal(next.SeenCommentIDs, []string{"c0", "c1", "c2"}) || next.ReadFailures != 0 || next.LastHeadSHA != "a" ||
		!next.LastCheckedAt.Equal(t0) || !next.UpdatedAt.Equal(t0) || next.LastSnapshot == nil || next.LastSnapshot.HeadSHA != "a" {
		t.Fatalf("%+v", next)
	}
	// The input stays untouched and the stored snapshot does not alias it.
	if !slices.Equal(w.SeenCommentIDs, []string{"c0"}) || w.LastSnapshot != nil || w.ReadFailures != 3 {
		t.Error("input changed", w)
	}
	snap.Checks[0].State = CheckSuccess
	snap.Comments[0].Body = "edited"
	if next.LastSnapshot.Checks[0].State != CheckFailure || next.LastSnapshot.Comments[0].Body != "old" {
		t.Error("snapshot aliases the caller")
	}
}

func TestChecks(t *testing.T) {
	ci := func(state CheckState) Check {
		return Check{Name: "ci", State: state, Required: true, URL: "https://ci/1"}
	}
	lint := func(state CheckState) Check { return Check{Name: "lint", State: state} }
	cases := []struct {
		name       string
		prev, snap Snapshot
		want       []TriggerKind
	}{
		{"new failure", open("a", ci(CheckPending)), open("a", ci(CheckFailure)), []TriggerKind{TriggerChecksFailed}},
		{"error counts", open("a", lint(CheckPending)), open("a", lint(CheckError)), []TriggerKind{TriggerChecksFailed}},
		{"cancelled does not", open("a", lint(CheckPending)), open("a", lint(CheckCancelled)), nil},
		{"still failing", open("a", ci(CheckFailure)), open("a", ci(CheckFailure)), nil},
		{"error to failure", open("a", lint(CheckError)), open("a", lint(CheckFailure)), nil},
		{"failing again on a new head", open("a", ci(CheckFailure)), open("b", ci(CheckFailure)), []TriggerKind{TriggerChecksFailed}},
		{"another check failed", open("a", ci(CheckFailure), lint(CheckSuccess)), open("a", ci(CheckFailure), lint(CheckFailure)), []TriggerKind{TriggerChecksFailed}},
		{"new check appears failing", open("a", ci(CheckPending)), open("a", ci(CheckPending), lint(CheckFailure)), []TriggerKind{TriggerChecksFailed}},
		{"required passed", open("a", ci(CheckPending), lint(CheckPending)), open("a", ci(CheckSuccess), lint(CheckPending)), []TriggerKind{TriggerRequiredChecksPassed}},
		{"already passed", open("a", ci(CheckSuccess)), open("a", ci(CheckSuccess), lint(CheckFailure)), []TriggerKind{TriggerChecksFailed}},
		{"passed again on a new head", open("a", ci(CheckSuccess)), open("b", ci(CheckSuccess)), []TriggerKind{TriggerRequiredChecksPassed}},
		{"one required still pending", open("a", ci(CheckPending)), open("a", ci(CheckSuccess), Check{Name: "e2e", State: CheckPending, Required: true}), nil},
		{"no required checks", open("a", lint(CheckPending)), open("a", lint(CheckSuccess)), nil},
		{"recovered", open("a", ci(CheckFailure)), open("a", ci(CheckSuccess)), []TriggerKind{TriggerRequiredChecksPassed}},
		{"optional check listed first", open("a", lint(CheckPending), ci(CheckPending)), open("a", lint(CheckPending), ci(CheckSuccess)), []TriggerKind{TriggerRequiredChecksPassed}},
		{"required check disappeared", open("a", ci(CheckPending)), open("a", lint(CheckSuccess)), nil},
	}
	for _, c := range cases {
		next, events, wake, reason := step(t, c.prev, c.snap)
		if !slices.Equal(kinds(events), c.want) || wake != (c.want != nil) || reason != "" || !next.Active {
			t.Errorf("%s: %v %v %q", c.name, kinds(events), wake, reason)
		}
	}
	_, events, _, _ := step(t, open("a"), open("a", ci(CheckFailure), lint(CheckError)))
	if len(events) != 1 || events[0].Summary != "Checks failed (2):" || !slices.Equal(events[0].Details, []string{"ci https://ci/1", "lint"}) {
		t.Errorf("%+v", events)
	}
}

func TestConflictAndMergeQueue(t *testing.T) {
	conflicted := open("a")
	conflicted.HasConflicts = true
	if _, events, wake, _ := step(t, open("a"), conflicted); !wake || !slices.Equal(kinds(events), []TriggerKind{TriggerConflict}) {
		t.Error("new conflict", kinds(events))
	}
	if _, events, wake, _ := step(t, conflicted, conflicted); wake || events != nil {
		t.Error("conflict persists", kinds(events))
	}
	queued, ejected := open("a"), open("a")
	queued.MergeQueue, ejected.MergeQueue = MergeQueueQueued, MergeQueueEjected
	if _, events, wake, _ := step(t, queued, ejected); !wake || !slices.Equal(kinds(events), []TriggerKind{TriggerMergeQueueEjected}) {
		t.Error("ejected", kinds(events))
	}
	if _, events, wake, _ := step(t, ejected, ejected); wake || events != nil {
		t.Error("still ejected", kinds(events))
	}
}

func TestComments(t *testing.T) {
	prev := open("a")
	prev.Comments = []Comment{{ID: "old", Author: "alice", Body: "seen"}}
	snap := open("a")
	snap.Comments = []Comment{
		{ID: "old", Author: "alice", Body: "seen"},
		{ID: "mine", Author: "hive-bot", Body: "I pushed a fix"},
		{ID: "c1", Author: "bob", Body: "/merge please"},
		{ID: "r1", Author: "carol", Body: "LGTM", IsReview: true, ReviewState: "APPROVED"},
		{ID: "c2", Author: "dave", Body: "@hive-bot ping"},
	}
	next, events, wake, reason := step(t, prev, snap)
	if !wake || reason != "" || !slices.Equal(kinds(events), []TriggerKind{TriggerReview, TriggerComment}) {
		t.Fatal(kinds(events), wake, reason)
	}
	if events[0].Summary != "New reviews from others (1):" || !slices.Equal(events[0].Details, []string{"carol (APPROVED): LGTM"}) ||
		events[1].Summary != "New comments from others (2):" || !slices.Equal(events[1].Details, []string{"bob: /merge please", "dave: @hive-bot ping"}) {
		t.Fatalf("%+v", events)
	}
	if !slices.Equal(next.SeenCommentIDs, []string{"old", "mine", "c1", "r1", "c2"}) || next.CommentOnlyWakes != 1 {
		t.Fatalf("%+v", next)
	}
	// Only the author's own comment is new: seen, but no wake.
	snap.Comments = append(snap.Comments, Comment{ID: "mine2", Author: "hive-bot"})
	again, events, wake, _ := Evaluate(next, snap, false, t0)
	if wake || events != nil || again.CommentOnlyWakes != 1 || !slices.Contains(again.SeenCommentIDs, "mine2") {
		t.Error("own comment", kinds(events), again.CommentOnlyWakes)
	}
}

func TestCommentOnlyWakesStopAtTen(t *testing.T) {
	w, _, _, _ := Evaluate(newWatch(), open("a"), false, t0)
	snap := open("a")
	for i := 1; i <= MaxCommentOnlyWakes; i++ {
		snap.Comments = append(snap.Comments, Comment{ID: strings.Repeat("c", i), Author: "bob"})
		var wake bool
		var reason string
		w, _, wake, reason = Evaluate(w, snap, false, t0)
		if !wake || w.CommentOnlyWakes != i {
			t.Fatal(i, wake, w.CommentOnlyWakes)
		}
		if i < MaxCommentOnlyWakes && (reason != "" || !w.Active) {
			t.Fatal(i, reason)
		}
		if i == MaxCommentOnlyWakes && (reason != StopMaxCommentWakes || w.Active || w.StopReason != StopMaxCommentWakes) {
			t.Fatal(i, reason, w.Active)
		}
	}
}

func TestOtherEventsResetCommentOnlyWakes(t *testing.T) {
	w, _, _, _ := Evaluate(newWatch(), open("a"), false, t0)
	w.CommentOnlyWakes = MaxCommentOnlyWakes - 1
	// Polls without a wake keep the count.
	if w, _, _, _ = Evaluate(w, open("a"), false, t0); w.CommentOnlyWakes != MaxCommentOnlyWakes-1 {
		t.Fatal(w.CommentOnlyWakes)
	}
	snap := open("a", Check{Name: "ci", State: CheckFailure})
	snap.Comments = []Comment{{ID: "c1", Author: "bob"}}
	next, events, wake, reason := Evaluate(w, snap, false, t0)
	if !wake || reason != "" || !next.Active || next.CommentOnlyWakes != 0 || !slices.Equal(kinds(events), []TriggerKind{TriggerChecksFailed, TriggerComment}) {
		t.Error(next.CommentOnlyWakes, kinds(events), reason)
	}
}

func TestMergedAndClosedStop(t *testing.T) {
	for _, state := range []PRState{StateMerged, StateClosed} {
		snap := open("a")
		snap.State = state
		snap.Comments = []Comment{{ID: "c1", Author: "bob", Body: "thanks"}}
		next, events, wake, reason := step(t, open("a"), snap)
		want := []TriggerKind{TriggerKind(state), TriggerComment}
		if !wake || reason != string(state) || next.Active || next.StopReason != string(state) || !slices.Equal(kinds(events), want) {
			t.Error(state, kinds(events), wake, reason)
		}
		// A watch that starts on a finished PR still tells the agent once.
		next, events, wake, reason = Evaluate(newWatch(), snap, false, t0)
		if !wake || reason != string(state) || next.Active || !slices.Equal(kinds(events), []TriggerKind{TriggerKind(state)}) {
			t.Error("baseline", state, kinds(events))
		}
	}
	// Merged takes precedence over the comment limit.
	w, _, _, _ := Evaluate(newWatch(), open("a"), false, t0)
	w.CommentOnlyWakes = MaxCommentOnlyWakes - 1
	snap := open("a")
	snap.State = StateMerged
	if _, _, _, reason := Evaluate(w, snap, false, t0); reason != "merged" {
		t.Error(reason)
	}
	// A state the package does not know neither wakes nor stops.
	snap.State = "draft"
	if next, events, wake, reason := Evaluate(w, snap, false, t0); wake || events != nil || reason != "" || !next.Active {
		t.Error("unknown state", kinds(events), reason)
	}
}

func TestThreadInactiveStops(t *testing.T) {
	snap := open("b", Check{Name: "ci", State: CheckFailure})
	w, _, _, _ := Evaluate(newWatch(), open("a"), false, t0)
	next, events, wake, reason := Evaluate(w, snap, true, t0.Add(time.Minute))
	if events != nil || wake || reason != StopThreadInactive || next.Active || next.StopReason != StopThreadInactive ||
		next.LastHeadSHA != "a" || !next.UpdatedAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("%+v %v", next, reason)
	}
}

func TestInactiveWatchIsUnchanged(t *testing.T) {
	w := newWatch()
	w.Active, w.StopReason = false, "merged"
	snap := open("a")
	snap.State = StateClosed
	next, events, wake, reason := Evaluate(w, snap, false, t0)
	if events != nil || wake || reason != "" || next.StopReason != "merged" || next.LastSnapshot != nil || !next.LastCheckedAt.IsZero() {
		t.Error(next, reason)
	}
	if next, stopped, reason := RecordReadFailure(w, t0); stopped || reason != "" || next.ReadFailures != 0 || !next.UpdatedAt.IsZero() {
		t.Error(next, reason)
	}
}

func TestReadFailuresStopAtEight(t *testing.T) {
	w := newWatch()
	for i := 1; i <= MaxReadFailures; i++ {
		var stopped bool
		var reason string
		w, stopped, reason = RecordReadFailure(w, t0.Add(time.Duration(i)*DefaultPollInterval))
		if w.ReadFailures != i || !w.LastCheckedAt.Equal(t0.Add(time.Duration(i)*DefaultPollInterval)) || !w.UpdatedAt.Equal(w.LastCheckedAt) {
			t.Fatal(i, w)
		}
		if last := i == MaxReadFailures; stopped != last || w.Active == last || (reason != "") != last || (reason == StopMaxReadFailures) != last || (w.StopReason == StopMaxReadFailures) != last {
			t.Fatal(i, stopped, reason, w.Active)
		}
	}
	// A successful read resets the count.
	w = newWatch()
	w, _, _ = RecordReadFailure(w, t0)
	if w, _, _, _ = Evaluate(w, open("a"), false, t0); w.ReadFailures != 0 {
		t.Error(w.ReadFailures)
	}
}

func TestCheckMergeHead(t *testing.T) {
	if CheckMergeHead("abc", "abc") != nil {
		t.Error("same head")
	}
	for _, c := range [][2]string{{"abc", "def"}, {"", ""}, {"", "abc"}, {"abc", ""}, {"abc", "ABC"}} {
		if CheckMergeHead(c[0], c[1]) != ErrHeadMoved {
			t.Error(c)
		}
	}
}

func TestSummaries(t *testing.T) {
	prev := open("a", Check{Name: "ci", State: CheckPending, Required: true})
	snap := open("a", Check{Name: "ci", State: CheckSuccess, Required: true})
	snap.HasConflicts, snap.MergeQueue = true, MergeQueueEjected
	_, events, _, _ := step(t, prev, snap)
	merged, closed := open("a"), open("a")
	merged.State, closed.State = StateMerged, StateClosed
	for _, s := range []Snapshot{merged, closed} {
		_, more, _, _ := step(t, open("a"), s)
		events = append(events, more...)
	}
	want := []Event{
		{Kind: TriggerRequiredChecksPassed, Summary: "All required checks passed."},
		{Kind: TriggerConflict, Summary: "The pull request now conflicts with its base branch."},
		{Kind: TriggerMergeQueueEjected, Summary: "The pull request was removed from the merge queue."},
		{Kind: TriggerMerged, Summary: "The pull request was merged. Watching stopped."},
		{Kind: TriggerClosed, Summary: "The pull request was closed without merging. Watching stopped."},
	}
	if !slices.EqualFunc(events, want, func(a, b Event) bool { return a.Kind == b.Kind && a.Summary == b.Summary && a.Details == nil }) {
		t.Errorf("%+v", events)
	}
}
