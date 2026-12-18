package usecase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// An in-memory reader limited to the two calls made while walking prefixes.
// An extra read fails immediately, including on a cyclic parent.
type historyStub struct {
	items     map[string][]domain.Turn
	turn      func(string) (domain.Turn, bool, error)
	remaining int
}

func (s *historyStub) History(_ context.Context, _ tx.ReadOnlyTx, id string) ([]domain.Turn, error) {
	if s.remaining == 0 {
		return nil, errors.New("unexpected history read")
	}
	s.remaining--
	return s.items[id], nil
}
func (s *historyStub) Turn(_ context.Context, _ tx.ReadOnlyTx, key string) (domain.Turn, bool, error) {
	return s.turn(key)
}

func TestAncestryFiltersEachSegmentBeforeJoining(t *testing.T) {
	current := domain.Thread{ID: "child", Project: "/p", Epoch: 3, Head: 3, Prefix: "parent"}
	ancestor := domain.Turn{Key: "parent", Status: domain.Completed, At: policy.Anchor{Thread: "base", Project: "/p", Epoch: 2, Head: 1}}
	items := map[string][]domain.Turn{"base": {ancestor}}
	add := func(id, key, project string, epoch, head uint64, status domain.Status) {
		items[id] = append(items[id], domain.Turn{Key: key, At: policy.Anchor{Thread: id, Project: project, Epoch: epoch, Head: head}, Status: status})
	}
	add("base", "later", "/p", 2, 2, domain.Completed)
	add("child", "previous", "/p", 2, 0, domain.Completed)
	add("child", "first", "/p", 3, 0, domain.Failed)
	add("child", "foreign", "/other", 3, 1, domain.Completed)
	add("child", "running", "/p", 3, 1, domain.Running)
	add("child", "last", "/p", 3, 2, domain.Interrupted)
	add("child", "future", "/p", 3, 3, domain.Completed)
	src := &historyStub{items: items, remaining: 2, turn: func(k string) (domain.Turn, bool, error) { return ancestor, k == "parent", nil }}
	got, err := readAncestry(t.Context(), tx.ReadOnly{}, src, current)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, v := range got.turns {
		keys = append(keys, v.Key)
	}
	if !slices.Equal(keys, []string{"parent", "first", "last"}) || len(items["child"]) != 6 || items["child"][0].Key != "previous" {
		t.Fatal(keys, items)
	}
}

func TestAncestryInvalidLinkDiscardsPartialResults(t *testing.T) {
	unavailable := errors.New("unavailable")
	for _, tc := range []struct {
		name            string
		found           bool
		project, prefix string
		status          domain.Status
		readErr, want   error
	}{
		{"missing", false, "/p", "", domain.Completed, nil, domain.ErrStale},
		{"running", true, "/p", "", domain.Running, nil, domain.ErrStale},
		{"different-project", true, "/q", "", domain.Completed, nil, domain.ErrStale},
		{"cycle", true, "/p", "key", domain.Completed, nil, ErrAncestry},
		{"repository", true, "/p", "", domain.Completed, unavailable, unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th := domain.Thread{ID: "current", Project: "/p", Prefix: "key", Head: 1}
			v := domain.Turn{Key: "key", Status: tc.status, At: policy.Anchor{Thread: "previous", Prefix: tc.prefix, Project: tc.project}}
			src := &historyStub{remaining: 2, items: map[string][]domain.Turn{"current": {{Key: "visible", At: th.Anchor(policy.Target{}, 0), Status: domain.Completed}}}, turn: func(string) (domain.Turn, bool, error) { return v, tc.found, tc.readErr }}
			src.items["current"][0].At.Head = 0
			out, err := readAncestry(t.Context(), tx.ReadOnly{}, src, th)
			if !errors.Is(err, tc.want) || len(out.turns) != 0 {
				t.Fatal(out, err)
			}
		})
	}
}

func TestAncestryDepthLimitsLinksNotTurns(t *testing.T) {
	for _, links := range []int{0, 1, 127, 128, 129} {
		t.Run(fmt.Sprint(links), func(t *testing.T) {
			var th domain.Thread
			anchors := map[string]domain.Turn{}
			src := &historyStub{remaining: links + 1, items: map[string][]domain.Turn{}, turn: func(key string) (domain.Turn, bool, error) {
				v, ok := anchors[key]
				return v, ok, nil
			}}
			prefix := ""
			count := 0
			for i := 0; i <= links; i++ {
				id := fmt.Sprint(i)
				th = domain.Thread{ID: id, Project: "/p", Prefix: prefix}
				suffixes := []string{"a", "b"}
				if i == 128 {
					suffixes = append(suffixes, "c")
				}
				count += len(suffixes)
				for _, suffix := range suffixes {
					v := domain.Turn{Key: id + suffix, Status: domain.Completed, At: th.Anchor(policy.Target{}, 0)}
					anchors[v.Key] = v
					src.items[id] = append(src.items[id], v)
					th.Head++
					prefix = v.Key
				}
			}
			a, err := readAncestry(t.Context(), tx.ReadOnly{}, src, th)
			if links == 129 {
				if !errors.Is(err, ErrAncestry) || len(a.turns) != 0 || src.remaining != 1 {
					t.Fatal(err, len(a.turns), src.remaining)
				}
				return
			}
			if err != nil || len(a.turns) != count || src.remaining != 0 {
				t.Fatal(err, len(a.turns), src.remaining)
			}
			for i := -1; i <= len(a.turns); i++ {
				got, err := a.prefixAt(i)
				switch {
				case i < 0 || i == len(a.turns):
					if got != "" || !errors.Is(err, domain.ErrMissing) {
						t.Fatal(i, got, err)
					}
				case i >= 256:
					if got != "" || !errors.Is(err, ErrAncestry) {
						t.Fatal(i, got, err)
					}
				default:
					if err != nil || got != fmt.Sprint(i/2)+[]string{"a", "b"}[i%2] {
						t.Fatal(i, got, err)
					}
				}
			}
		})
	}
}
