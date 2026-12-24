package domain

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"testing"
)

var (
	//go:embed testdata/goal.txt
	goalCases string
	//go:embed testdata/notes.txt
	noteCases string
)

type goalRow struct {
	Text, Auto, Cleared, Proposal int
	Revision                      uint64
}

func goalText(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint("Goal number ", n)
}

func (r goalRow) thread() Thread {
	return Thread{Goal: goalText(r.Text), GoalAuto: r.Auto == 1, GoalCleared: r.Cleared == 1, GoalProposal: goalText(r.Proposal), GoalRevision: r.Revision}
}

func TestGoalsMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(goalCases), "\n")
	if len(rows) != 160 {
		t.Fatal(len(rows))
	}
	for _, row := range rows {
		var kind string
		var before, after goalRow
		var a, b int
		if _, err := fmt.Sscan(row, &kind, &before.Text, &before.Auto, &before.Cleared, &before.Proposal, &before.Revision, &a, &b,
			&after.Text, &after.Auto, &after.Cleared, &after.Proposal, &after.Revision); err != nil {
			t.Fatal(row, err)
		}
		got := before.thread()
		changed := before != after
		if kind == "draft" {
			reason := ""
			if b == 1 {
				reason = "The scope changed"
			}
			if ok := got.ApplyGoalDraft(goalText(a), reason); ok != changed {
				t.Error(row, ok)
			}
		} else if err := got.ResolveGoal(a == 1, uint64(b)); (err == nil) != changed || err != nil && !errors.Is(err, ErrGoalChanged) {
			t.Error(row, err)
		}
		want := after.thread()
		if got.Goal != want.Goal || got.GoalAuto != want.GoalAuto || got.GoalCleared != want.GoalCleared || got.GoalProposal != want.GoalProposal || got.GoalRevision != want.GoalRevision {
			t.Errorf("%s: %+v", row, got)
		}
	}
}

func TestNoteProtectionMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(noteCases), "\n")
	if len(rows) != 12 {
		t.Fatal(rows)
	}
	agentRun := Author{Provider: "claude", Thread: "t", Run: "r"}
	for _, row := range rows {
		f := strings.Fields(row)
		m := Memory{Project: "/p"}
		if f[1][0] == '1' {
			by := Author{}
			if f[1][1] == '1' {
				by = agentRun
			}
			setNote(&m, "note", "old", by)
		}
		var err error
		if f[0] == "write" {
			by := Author{}
			if f[1][2] == '1' {
				by = agentRun
			}
			_, err = m.Change("note", new("new"), by, false)
		} else {
			_, err = m.Consolidate("merged", "new", []string{"note"}, agentRun)
		}
		if (err == nil) != (f[2] == "1") {
			t.Error(row, err)
		}
	}
}
