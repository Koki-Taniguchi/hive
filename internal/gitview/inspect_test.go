package gitview

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

type revisions struct {
	id, base           string
	commitErr, baseErr error
	lookups            []string
}

func (r *revisions) Commit(ctx context.Context, ref string) (string, error) {
	r.lookups = append(r.lookups, "commit "+ref)
	return r.id, r.commitErr
}

func (r *revisions) MergeBase(ctx context.Context, id string) (string, error) {
	r.lookups = append(r.lookups, "base "+id)
	return r.base, r.baseErr
}

func TestCheckoutOnlyViewsDoNotResolveRevisions(t *testing.T) {
	for _, tc := range []struct {
		q    domain.Inspection
		want []string
	}{
		{domain.Inspection{Action: "branches"}, []string{"branch", "--list", "--all", "--no-color"}},
		{domain.Inspection{Action: "commits"}, []string{"log", "--max-count=100", "--format=%H %s"}},
		{domain.Inspection{Action: "worktrees"}, []string{"worktree", "list", "--porcelain"}},
		{domain.Inspection{Action: "status"}, []string{"status", "--short", "--branch", "--"}},
		{domain.Inspection{Action: "status", Path: "-file"}, []string{"status", "--short", "--branch", "--", "-file"}},
		{domain.Inspection{Action: "diff"}, []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "HEAD", "--"}},
		{domain.Inspection{Action: "diff", Source: "working", IgnoreSpace: true, Path: "space here", Search: "alpha"}, []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--ignore-all-space", "HEAD", "--", "space here"}},
	} {
		got, err := Arguments(t.Context(), nil, domain.Thread{}, domain.Turn{}, tc.q)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Error(tc.q, got, err)
		}
	}
}

func TestDiffPinsExplicitAndDefaultRevisions(t *testing.T) {
	for _, length := range []int{40, 64} {
		id, base := strings.Repeat("4", length), strings.Repeat("f", length)
		th := domain.Thread{Workspace: domain.Workspace{Base: "saved"}}
		for _, tc := range []struct {
			source, ref string
			calls, args []string
		}{
			{"base", "", []string{"commit saved", "base " + id}, []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", base, "--", "x"}},
			{"base", "main", []string{"commit main", "base " + id}, []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", base, "--", "x"}},
			{"commit", "topic", []string{"commit topic"}, []string{"show", "--no-ext-diff", "--no-textconv", "--no-color", "--format=", id, "--", "x"}},
		} {
			r := &revisions{id: id, base: base}
			got, err := Arguments(t.Context(), r, th, domain.Turn{}, domain.Inspection{Action: "diff", Source: tc.source, Revision: tc.ref, Path: "x"})
			if err != nil || !slices.Equal(got, tc.args) || !slices.Equal(r.lookups, tc.calls) {
				t.Error(tc, got, err, r.lookups)
			}
		}
	}
}

func TestInvalidOptionsNeverStartARevisionLookup(t *testing.T) {
	th := domain.Thread{Workspace: domain.Workspace{Base: "fallback"}}
	for _, q := range []domain.Inspection{
		{}, {Action: "invalid"}, {Action: "diff", Source: "wrong"}, {Action: "status", Source: "working"},
		{Action: "branches", Path: "x"}, {Action: "commits", IgnoreSpace: true}, {Action: "worktrees", Revision: "main"},
		{Action: "status", Path: "/p/out"}, {Action: "diff", Source: "base", Path: "../sibling"},
		{Action: "diff", Revision: "main"}, {Action: "diff", Source: "turn", Revision: "main"},
		{Action: "diff", Source: "commit"}, {Action: "diff", Source: "commit", Revision: "-foo"},
		{Action: "diff", Source: "base", Revision: "x\ny"}, {Action: "diff", Source: "base", Revision: "x\ry"},
		{Action: "diff", Source: "commit", Revision: "x\x00y"},
	} {
		r := &revisions{}
		if args, err := Arguments(t.Context(), r, th, domain.Turn{}, q); args != nil || err == nil || len(r.lookups) != 0 {
			t.Errorf("%q: %v %v %v", q.Action, args, err, r.lookups)
		}
	}
}

func TestResolutionFailsClosedEvenWithPartialOutput(t *testing.T) {
	lost := errors.New("revision lookup failed")
	full := strings.Repeat("c", 64)
	for _, tc := range []struct {
		r    revisions
		want error
		n    int
	}{
		{revisions{id: full, commitErr: lost}, lost, 1},
		{revisions{id: "short"}, errRevision, 1},
		{revisions{id: "cafe"}, errRevision, 1},
		{revisions{id: strings.Repeat("z", 64)}, errRevision, 1},
		{revisions{id: full, base: full, baseErr: lost}, lost, 2},
		{revisions{id: full, base: full[:40]}, errRevision, 2},
		{revisions{id: full, base: strings.Repeat("Z", 64)}, errRevision, 2},
	} {
		got, err := Arguments(t.Context(), &tc.r, domain.Thread{}, domain.Turn{}, domain.Inspection{Action: "diff", Source: "base", Revision: "main"})
		if got != nil || !errors.Is(err, tc.want) || len(tc.r.lookups) != tc.n {
			t.Error(got, err, tc.r)
		}
	}
}

func TestTurnDiffRequiresCompleteMatchingSnapshots(t *testing.T) {
	for _, size := range []int{40, 64} {
		head := strings.Repeat("5", size)
		v := domain.Turn{Before: domain.Snapshot{Head: head, Tree: strings.Repeat("a", size)}, After: domain.Snapshot{Head: head, Tree: strings.Repeat("b", size)}}
		v.At.Thread = "th"
		q := domain.Inspection{Action: "diff", Source: "turn"}
		got, err := Arguments(t.Context(), nil, domain.Thread{ID: "th"}, v, q)
		want := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", v.Before.Tree, v.After.Tree, "--"}
		if err != nil || !slices.Equal(got, want) {
			t.Fatal(got, err)
		}
		for _, change := range []func(*domain.Turn){
			func(x *domain.Turn) { x.At.Thread = "other" },
			func(x *domain.Turn) { x.Before.Head = "" },
			func(x *domain.Turn) { x.Before.Head = ""; x.After.Head = "" },
			func(x *domain.Turn) { x.Before.Head = strings.Repeat("z", size); x.After.Head = x.Before.Head },
			func(x *domain.Turn) { x.After.Head = x.After.Tree },
			func(x *domain.Turn) { x.Before.Tree = "" },
			func(x *domain.Turn) { x.After.Tree = "--output" },
			func(x *domain.Turn) { x.Before.Tree = strings.Repeat("z", size) },
			func(x *domain.Turn) { x.After.Tree = strings.Repeat("z", size) },
			func(x *domain.Turn) { x.Before.Tree = strings.Repeat("e", 104-size) },
			func(x *domain.Turn) { x.After.Tree = strings.Repeat("e", 104-size) },
		} {
			bad := v
			change(&bad)
			if args, err := Arguments(t.Context(), nil, domain.Thread{ID: "th"}, bad, q); args != nil || !errors.Is(err, errCheckpoint) {
				t.Error(bad, err)
			}
		}
		v.At.Thread = ""
		if args, err := Arguments(t.Context(), nil, domain.Thread{}, v, q); args != nil || !errors.Is(err, errCheckpoint) {
			t.Fatal(args, err)
		}
	}
}

func TestFilterPreservesLineOrderAndDuplicates(t *testing.T) {
	const raw = "\n\nx\nAb\nxyz\n\nx\nz\n"
	for search, want := range map[string]string{"": raw, "x": "x\nxyz\nx", "a": "", "b": "Ab", "z": "xyz\nz", "x\nA": ""} {
		if got := Filter(raw, search); got != want {
			t.Errorf("%q = %q, want %q", search, got, want)
		}
	}
}

func TestFilterMatchesLineSelectionProperty(t *testing.T) {
	testprop.Config{Cases: 200}.Check(t, func(raw, part string) bool {
		raw = "begin\n" + raw + "\n" + part + "\n" + part + " suffix\n"
		var want []string
		for line := range strings.SplitSeq(raw, "\n") {
			if strings.Contains(line, part) {
				want = append(want, line)
			}
		}
		return Filter(raw, part) == strings.Join(want, "\n")
	})
}
