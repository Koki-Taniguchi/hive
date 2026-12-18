package history

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func correctFragment(f Fragment, original string) bool {
	return f.Missing >= 0 && len(f.Start)+f.Missing+len(f.End) == len(original) &&
		strings.HasPrefix(original, f.Start) && strings.HasSuffix(original, f.End) && utf8.ValidString(f.Start) && utf8.ValidString(f.End)
}
func TestExcerptsPreserveLatestAndOpeningBoundaries(t *testing.T) {
	opening := Exchange{User: "goal: 報告", Assistant: "not recent", Outcome: "completed"}
	skip := Exchange{User: "ignore", Assistant: "older answer", Outcome: "failed"}
	long := "FIRST\n" + strings.Repeat("内容 & <input> 🧑‍💻", 10000) + "\nLAST"
	latest := Exchange{User: "resume now", Assistant: long, Outcome: "interrupted", Imported: true,
		Steers: []Instruction{{Text: "old steer", Delivery: "accepted"}, {Text: "final steer", Delivery: "queued"}}}
	notes, global := map[string]string{"style": "短く"}, map[string]string{"style": "avoid >"}
	for _, turns := range [][]Exchange{{latest}, {opening, latest}, {opening, skip, latest}, {{User: long}, skip, latest}, {{User: "", Assistant: "import"}, latest}} {
		for _, limit := range []int{1024, 16000, 64000} {
			h, err := ForTurn("continue", turns, notes, global, 0, limit)
			var v Snapshot
			if err != nil || !h.Excerpt || h.Omitted != len(turns) || len(h.Context) > limit || json.Unmarshal([]byte(h.Context), &v) != nil || v.Excerpt == nil || v.Omitted != len(turns) {
				t.Fatal(len(turns), limit, len(h.Context), err)
			}
			if !reflect.DeepEqual(v.Memory, notes) || !reflect.DeepEqual(v.Global, global) || strings.Contains(h.Context, "old steer") || strings.Contains(h.Context, "ignore") {
				t.Fatal("incorrect context")
			}
			e := v.Excerpt
			if !e.Imported || e.Outcome != latest.Outcome || e.User.Start != latest.User || e.Steer == nil || e.Steer.Start != "final steer" || e.Delivery != "queued" || e.SteersOmitted != 1 {
				t.Fatal(e)
			}
			if len(turns) == 1 || turns[0].User == "" {
				if e.Opening != nil {
					t.Fatal("invalid opening")
				}
			} else if e.Opening == nil || !correctFragment(*e.Opening, turns[0].User) {
				t.Fatal("lost goal")
			}
			if !correctFragment(e.Assistant, long) || !strings.HasPrefix(e.Assistant.Start, "FIRST\n") || !strings.HasSuffix(e.Assistant.End, "\nLAST") || e.Assistant.Missing == 0 {
				t.Fatal("incomplete excerpt")
			}
		}
	}
}

func TestPreferWholeTurnsAndRespectTinyWindows(t *testing.T) {
	recent := Exchange{User: "now", Assistant: "done", Outcome: "completed"}
	first := Exchange{User: "ask", Assistant: strings.Repeat("x", 8000)}
	for _, turns := range [][]Exchange{nil, {recent}, {recent, recent}, {first, recent}} {
		raw, n, e := Build("q", turns, nil, 0, 1024)
		h, err := ForTurn("q", turns, nil, nil, 0, 1024)
		if e != nil || err != nil || h.Excerpt || h.Omitted != n || h.Context != raw {
			t.Fatal(h, e, err)
		}
	}
	for _, cap := range []int{80, 300, 1024} {
		prompt := "question"
		h, err := ForTurn(prompt, []Exchange{first}, nil, nil, 2*(cap+len(prompt)+256), 64000)
		if err != nil || len(h.Context) > cap || h.Excerpt != (cap == 1024) || !strings.Contains(h.Context, "ask") {
			t.Fatal(h, err)
		}
	}
	h, err := ForTurn("long", []Exchange{first}, nil, nil, 1, 0)
	if err != ErrBudget || h != (Handoff{}) {
		t.Fatal(h, err)
	}
}

func TestExcerptThresholdAndEscapes(t *testing.T) {
	// The first complete exchange fits, the latest does not.
	last := Exchange{User: "last", Assistant: strings.Repeat("<", 750), Outcome: "completed"}
	latest := []Exchange{{User: "begin"}, last}
	raw := excerpt(latest, Snapshot{}, 1024)
	var v Snapshot
	if json.Unmarshal([]byte(raw), &v) != nil || v.Excerpt == nil {
		t.Fatal(raw)
	}
	*v.Excerpt.Opening = Fragment{Missing: 5}
	v.Excerpt.User = Fragment{Missing: 4}
	v.Excerpt.Assistant = Fragment{Missing: 750}
	base, _ := json.Marshal(v)
	for _, delta := range []int{-1, 0, 1} {
		limit := len(base) + 256 + delta
		h, err := ForTurn("q", latest, nil, nil, 0, limit)
		if err != nil || h.Excerpt != (delta >= 0) || len(h.Context) > limit {
			t.Fatal(limit, h, err)
		}
	}
}
func TestFragmentSelectionProperty(t *testing.T) {
	testprop.Config{Cases: 2000, Seed: 107}.Check(t, func(s string, raw uint16) bool {
		s = "🌐<&>" + s + strings.Repeat("文\n\u2028\\", 30) + "💡"
		limit := int(raw)%1024 + 64
		got := fit(s, limit)
		return correctFragment(got, s) && encoded(got) <= limit && (got.Missing == 0) == (encoded(Fragment{Start: s}) <= limit)
	})
}
func FuzzForTurn(f *testing.F) {
	f.Add("初回の依頼", "続けて", strings.Repeat("文<&>", 44), uint16(490))
	f.Add("", "", strings.Repeat("\x00", 136), uint16(600))
	f.Add("goal", "last", "", uint16(40))
	f.Fuzz(func(t *testing.T, first, user, reply string, budget uint16) {
		if len(first)+len(user)+len(reply) > 65536 || !utf8.ValidString(first) || !utf8.ValidString(user) || !utf8.ValidString(reply) {
			return
		}
		limit := int(budget)%MaxBytes + 1
		turns := []Exchange{{User: first}, {User: user, Assistant: reply, Outcome: "failed"}}
		p, err := ForTurn("same", turns, nil, nil, 0, limit)
		if err == ErrBudget && p == (Handoff{}) {
			return
		}
		var v Snapshot
		if err != nil || len(p.Context) > limit || json.Unmarshal([]byte(p.Context), &v) != nil || v.Omitted != p.Omitted || p.Excerpt != (v.Excerpt != nil) {
			t.Fatal(err, limit, p)
		}
		if x := v.Excerpt; x != nil {
			if !correctFragment(x.User, user) || !correctFragment(x.Assistant, reply) || x.Opening != nil && !correctFragment(*x.Opening, first) {
				t.Fatal("invalid slice")
			}
		}
	})
}

func TestExcerptSharesAndAbsentFields(t *testing.T) {
	const n = 5000
	all := strings.Repeat("a", n)
	blank := Fragment{Missing: n}
	for _, reply := range []bool{true, false} {
		latest := Exchange{User: all, Steers: []Instruction{{Text: all, Delivery: "accepted"}}, Outcome: "interrupted"}
		expected := Excerpt{Opening: &blank, User: blank, Steer: &blank, Delivery: "accepted", Outcome: "interrupted"}
		weights := []int{1, 2, 1}
		if reply {
			latest.Assistant = all
			expected.Assistant = blank
			weights = append(weights, 4)
		}
		shell, _ := json.Marshal(Snapshot{Excerpt: &expected, Omitted: 2})
		budget := len(shell) + 2048
		h, err := ForTurn("now", []Exchange{{User: all}, latest}, nil, nil, 0, budget)
		if err != nil || !h.Excerpt || len(h.Context) != budget {
			t.Fatal(reply, budget, err, len(h.Context))
		}
		var v Snapshot
		if json.Unmarshal([]byte(h.Context), &v) != nil || v.Excerpt == nil {
			t.Fatal(h)
		}
		e := v.Excerpt
		if !reply && e.Assistant != (Fragment{}) {
			t.Fatal(e.Assistant)
		}
		total := 4
		if reply {
			total = 8
		}
		for i, w := range weights {
			f := []Fragment{*e.Opening, e.User, *e.Steer, e.Assistant}[i]
			if !correctFragment(f, all) || encoded(f)-encoded(blank) != 2048*w/total {
				t.Fatal(reply, i, f)
			}
		}
	}
}

func TestFitAtEachExactEncodedSize(t *testing.T) {
	// Pick distinct bytes at the start and end. An odd number of bytes
	// retains the extra byte at the end of the message.
	s := "0123456789" + strings.Repeat("a", 500) + "ABCDEFGHIJ"
	for i := 0; i <= 90; i++ {
		want := Fragment{Start: s[:i/2], End: s[len(s)-(i+1)/2:], Missing: len(s) - i}
		if v := fit(s, encoded(want)); v != want {
			t.Fatal(i, want, v)
		}
	}
	if v := fit(s, encoded(Fragment{Start: s})); v != (Fragment{Start: s}) {
		t.Fatal(v)
	}
}

func TestDefaultContextWindowBoundary(t *testing.T) {
	notes := map[string]string{"q": "x"}
	raw, _ := json.Marshal(Snapshot{Memory: notes})
	prompt := strings.Repeat("x", 96000-len(raw)-256)
	for _, window := range []int{-1, 0, 128000} {
		if v, err := ForTurn(prompt, nil, notes, nil, window, 0); err != nil || v.Context != string(raw) {
			t.Fatal(v, err)
		}
		if _, err := ForTurn(prompt+"x", nil, notes, nil, window, 0); err != ErrBudget {
			t.Fatal(err)
		}
	}
}

// Enumerate every possible byte split using valid prefixes and suffixes.
// This oracle has no binary search or byte indexing into a partial rune.
func referenceFragment(s string, limit int) Fragment {
	if full := (Fragment{Start: s}); encoded(full) <= limit {
		return full
	}
	best := Fragment{Missing: len(s)}
	for n := 0; n < len(s); n++ {
		left, right := s[:n/2], s[len(s)-(n+1)/2:]
		for !utf8.ValidString(left) {
			left = left[:len(left)-1]
		}
		for !utf8.ValidString(right) {
			right = right[1:]
		}
		candidate := Fragment{Start: left, End: right, Missing: len(s) - len(left) - len(right)}
		if encoded(candidate) <= limit {
			best = candidate
		}
	}
	return best
}

func TestExcerptFitMatchesEveryFeasibleSplit(t *testing.T) {
	for _, s := range []string{"🐝" + strings.Repeat("蜜", 19) + "🐝", "<test>&\n" + strings.Repeat("あa", 12) + "🌱", "\\\"" + strings.Repeat("日", 30) + "abc"} {
		for limit := encoded(Fragment{Missing: len(s)}); limit <= encoded(Fragment{Start: s}); limit++ {
			if got, want := fit(s, limit), referenceFragment(s, limit); got != want {
				t.Fatalf("limit %d: got %+v, want %+v", limit, got, want)
			}
		}
	}
}
