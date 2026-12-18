package usecase

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestForkCopiesOnlyStateAtTheChosenTurn(t *testing.T) {
	a := ancestry{turns: []domain.Turn{{Key: "one"}, {Key: "two"}}, inheritable: 2}
	parent := domain.Thread{ID: "source", Project: "/p", Head: 2, Plan: true, Target: policy.Target{Provider: "a"}, Permission: policy.Auto, Workspace: domain.Workspace{Directory: "/checkout", Checkpoints: true}, LimitedBy: "two"}
	for _, tc := range []struct {
		at, compacted, point, through string
		newTree                       bool
	}{
		{"", "one", "two", "one", false},
		{"one", "one", "one", "one", false},
		{"one", "two", "one", "", false},
		{"two", "missing", "two", "", true},
		{"", "two", "two", "two", true},
	} {
		parent.CompactedThrough = tc.compacted
		dst := domain.Thread{ID: "fork"}
		if err := a.applyFork(&dst, parent, Submit{AtTurn: tc.at, Worktree: tc.newTree}); err != nil {
			t.Fatal(err)
		}
		want := domain.Thread{ID: "fork", Parent: "source", Project: "/p", Target: parent.Target, Plan: true, Prefix: tc.point, CompactedThrough: tc.through}
		if !tc.newTree {
			want.Workspace = parent.Workspace
		}
		if dst != want {
			t.Fatalf("%+v: got %+v want %+v", tc, dst, want)
		}
	}
}

func TestForkRefusesAnUnreachableAnchorWithoutChangingTheDestination(t *testing.T) {
	for _, tc := range []struct {
		a      ancestry
		at     string
		target error
	}{
		{ancestry{}, "", errEmptyFork},
		{ancestry{turns: []domain.Turn{{Key: "x"}}, inheritable: 1}, "other", domain.ErrMissing},
		{ancestry{turns: []domain.Turn{{Key: "x"}}}, "x", ErrAncestry},
	} {
		before := domain.Thread{ID: "fork"}
		got := before
		err := tc.a.applyFork(&got, domain.Thread{ID: "source"}, Submit{AtTurn: tc.at})
		if !errors.Is(err, tc.target) || got != before {
			t.Fatal(got, err)
		}
	}
}

func TestRewindSelectsTheMatchingSideOfTheCheckpoint(t *testing.T) {
	before := domain.Snapshot{Head: "base", Tree: "tree0"}
	after := domain.Snapshot{Head: "commit", Tree: "tree1"}
	a := ancestry{turns: []domain.Turn{{Key: "one", Before: before}, {Key: "two", Before: before, After: after}}, inheritable: 2}
	original := domain.Thread{ID: "id", Epoch: 9, Head: 2, Project: "/p", Workspace: domain.Workspace{Directory: "/old", Branch: "topic", Base: "old", Checkpoints: true}, Prefix: "previous", CompactedThrough: "one", LimitedBy: "two", Permission: policy.Auto, Plan: true}
	for _, tc := range []struct {
		key    string
		opts   Rewind
		prefix string
		snap   domain.Snapshot
	}{
		{"one", Rewind{Before: true}, "", before},
		{"two", Rewind{Before: true, Files: true}, "one", before},
		{"two", Rewind{Files: true}, "two", after},
		{"two", Rewind{}, "two", after},
	} {
		next, snap, err := a.planRewind(original, tc.key, tc.opts, "/home")
		want := domain.Thread{ID: "id", Project: "/p", Epoch: 10, Prefix: tc.prefix, Workspace: original.Workspace, Plan: true}
		if tc.opts.Files {
			want.Workspace = domain.Workspace{Directory: "/home/worktrees/id-rewind-10", Branch: "hive/id-rewind-10", Base: tc.snap.Head, Checkpoints: true}
		}
		if err != nil || snap != tc.snap || next != want {
			t.Fatalf("%+v: got %+v %+v %v want %+v", tc, next, snap, err, want)
		}
	}
}
func TestFileRewindRequiresEveryCheckpointField(t *testing.T) {
	for _, tc := range []struct{ home, branch, head, tree string }{
		{"relative", "branch", "head", "tree"},
		{"/h", "", "head", "tree"},
		{"/h", "branch", "", "tree"},
		{"/h", "branch", "head", ""},
	} {
		orig := domain.Thread{ID: "id", Workspace: domain.Workspace{Branch: tc.branch}}
		a := ancestry{turns: []domain.Turn{{Key: "one", After: domain.Snapshot{Head: tc.head, Tree: tc.tree}}}, inheritable: 1}
		got, snap, err := a.planRewind(orig, "one", Rewind{Files: true}, tc.home)
		if err == nil || got != (domain.Thread{}) || snap != (domain.Snapshot{}) {
			t.Fatal(tc, got, snap, err)
		}
		if _, _, err := a.planRewind(orig, "one", Rewind{}, tc.home); err != nil {
			t.Fatal(tc, err)
		}
	}
}
