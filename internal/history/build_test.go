package history

import (
	"encoding/json"
	"errors"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestRoomAndExactBudget(t *testing.T) {
	for w, want := range map[int]int{1024: 512, 32768: 16768, 64_000: 48_000, 128_000: 96_000, 65537: 49153} {
		if got := Available(w); got != want {
			t.Fatal(w, got, want)
		}
	}
	if raw, omitted, err := Build(strings.Repeat("日", 120000), nil, nil, 0, 0); err != nil || raw != "" || omitted != 0 {
		t.Fatal(raw, omitted, err)
	}
	notes := map[string]string{"note": "中<&>\n\""}
	raw, omitted, err := Build("p", nil, notes, 0, 0)
	if raw != `{"project_notes":{"note":"中\u003c\u0026\u003e\n\""}}` || err != nil || omitted != 0 {
		t.Fatal(raw, omitted, err)
	}
	size := len(raw)
	for _, test := range []struct {
		window, limit int
		ok            bool
	}{
		{4096, size, true}, {4096, size - 1, false}, {2 * (257 + size), 0, true}, {2 * (256 + size), 0, false},
	} {
		got, n, e := Build("x", nil, notes, test.window, test.limit)
		if test.ok && (got != raw || e != nil || n != 0) || !test.ok && (!errors.Is(e, ErrBudget) || got != "" || n != 0) {
			t.Fatal(test, got, n, e)
		}
	}
	for _, test := range []struct {
		n, limit int
		ok       bool
	}{{64000, 0, false}, {16000, 20000, true}, {64000, 100000, false}, {63900, 100000, true}} {
		_, _, err := Build("x", nil, map[string]string{"x": strings.Repeat("a", test.n)}, 0, test.limit)
		if (err == nil) != test.ok {
			t.Fatal(test, err)
		}
	}
}

func TestSerializedLimits(t *testing.T) {
	// The budget applies to the JSON envelope, not just the note's value.
	const overhead = len("{\"project_notes\":{\"m\":\"\"}}")
	for _, tt := range []struct{ limit, ceiling, promptBytes int }{
		{0, 64_000, 1},
		{100_000, 64_000, 1},
		{0, 1_024, 96_000 - 256 - 1_024},
	} {
		for _, delta := range []int{-1, 0, 1} {
			size := tt.ceiling + delta
			notes := map[string]string{"m": strings.Repeat("a", size-overhead)}
			raw, omitted, err := Build(strings.Repeat("x", tt.promptBytes), nil, notes, 0, tt.limit)
			if delta > 0 {
				if !errors.Is(err, ErrBudget) || raw != "" || omitted != 0 {
					t.Fatal(tt, size, len(raw), omitted, err)
				}
			} else if len(raw) != size || omitted != 0 || err != nil {
				t.Fatal(tt, size, len(raw), omitted, err)
			}
		}
	}
	if _, _, err := Build("x", nil, map[string]string{"m": "a"}, 1, 0); !errors.Is(err, ErrBudget) {
		t.Fatal(err)
	}
}

func TestLongOpeningAndNoGaps(t *testing.T) {
	x := []Exchange{{User: "original", Assistant: strings.Repeat("x", 10000), Outcome: "completed"}, {User: "ignore", Assistant: "old", Outcome: "completed"}, {User: "huge", Assistant: strings.Repeat("y", 10000), Outcome: "failed"}, {User: "recent", Assistant: "partial", Outcome: "interrupted"}}
	raw, n, err := Build("now", x, nil, 0, 300)
	if n != 3 || err != nil || !strings.Contains(raw, "original") || !strings.Contains(raw, "partial") || strings.Contains(raw, "ignore") || strings.Contains(raw, "huge") {
		t.Fatal(raw, n, err)
	}
	x[0].User = strings.Repeat("a", 4096)
	raw, n, err = Build("now", x, nil, 0, 300)
	if n != 3 || err != nil || strings.Contains(raw, "first") || !strings.Contains(raw, "recent") {
		t.Fatal(raw, n, err)
	}
}

// Exhaustive reference for short histories, independent of the efficient
// selector. Prefer an opening request, the longest suffix, then its full reply.
func exhaustive(turns []Exchange, notes map[string]string, limit int) (string, int) {
	encode := func(v Snapshot) string { b, _ := json.Marshal(v); return string(b) }
	for _, keep := range []bool{true, false} {
		for pos := 1; pos <= len(turns); pos++ {
			v := Snapshot{Memory: notes, Recent: turns[pos:], Omitted: pos}
			if keep {
				v.First = &turns[0]
				v.Omitted--
				if s := encode(v); len(s) <= limit {
					return s, v.Omitted
				}
				v.First = nil
				v.Omitted++
				v.Opening = turns[0].User
			}
			if s := encode(v); len(s) <= limit {
				return s, v.Omitted
			}
		}
	}
	return "", 0
}
func check(t *testing.T, turns []Exchange, notes map[string]string, limit int) bool {
	t.Helper()
	want, count := exhaustive(turns, notes, limit)
	got, n, err := Build("same", turns, notes, 0, limit)
	if got != want || n != count || (err != nil) != (want == "") || len(got) > limit {
		t.Logf("limit=%d want=%s (%d), got=%s (%d) err=%v", limit, want, count, got, n, err)
		return false
	}
	return true
}
func TestSelectionProperty(t *testing.T) {
	prop := func(seed int64) bool {
		rng := rand.New(rand.NewSource(seed))
		text := func() string {
			sample := []string{"<&>", "\n", "the", "🧑‍💻", "試す", string(rune(0)), `\`, `"`}
			return strings.Repeat(sample[rng.Intn(len(sample))], rng.Intn(37)+1)
		}
		turns := make([]Exchange, 1+rng.Intn(14))
		for i := range turns {
			turns[i] = Exchange{User: text(), Assistant: text(), Outcome: "completed"}
			if rng.Intn(3) == 0 {
				turns[i].Steers = []Instruction{{Text: text(), Delivery: "accepted"}}
			}
		}
		return check(t, turns, map[string]string{"n": text()}, 1+rng.Intn(1500))
	}
	testprop.Config{Cases: 300, Seed: 731}.Check(t, prop)
}

func FuzzBuild(f *testing.F) {
	f.Add("依頼", "<script>", "new", uint16(220))
	f.Add("hello", "123", "", uint16(70))
	f.Fuzz(func(t *testing.T, a, b, c string, budget uint16) {
		if !utf8.ValidString(a) || !utf8.ValidString(b) || !utf8.ValidString(c) || len(a)+len(b)+len(c) > 8192 {
			return
		}
		turns := []Exchange{{User: "a" + a, Assistant: b, Outcome: "completed"}, {User: "middle", Assistant: c, Outcome: "interrupted"}, {User: "last", Assistant: a, Outcome: "failed"}}
		if !check(t, turns, map[string]string{"m": c}, 1+int(budget)%MaxBytes) {
			t.Fail()
		}
	})
}
func TestGlobalOnlyFitsExactlyAtDefaultWindow(t *testing.T) {
	global := map[string]string{"style": "short"}
	const want = `{"global_notes":{"style":"short"}}`
	prompt := strings.Repeat("x", 96000-256-len(want))
	if got, omitted, err := BuildWithMemory(prompt, nil, nil, global, 0, 0); err != nil || got != want || omitted != 0 {
		t.Fatal(got, omitted, err)
	}
	if _, _, err := BuildWithMemory(prompt+"!", nil, nil, global, 0, 0); err != ErrBudget {
		t.Fatal(err)
	}
}
