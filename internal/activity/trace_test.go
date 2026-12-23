package activity

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestLifecycle(t *testing.T) {
	var events []Event
	tr := Trace{Details: true, Observe: func(e Event) { events = append(events, e) }}
	id := "wire-id-only"
	tr.Start("", Command, "")
	tr.Start(strings.Repeat("x", 257), Read, "")
	tr.Start("unknown", "forged", "")
	tr.Start(id, Command, "raw input")
	tr.Start(id, Read, "duplicate")
	tr.Start("second", Edit, "patch")
	if tr.CommandRunning("second") || tr.Delta("second", "non-command") {
		t.Fatal("unexpected output")
	}
	tr.End("third", Other, Running, nil, "", "")
	tr.End("never-seen", "", Completed, nil, "", "")
	tr.End(id, Read, Completed, nil, "", "")
	if tr.Delta("other", "unknown") {
		t.Fatal("unmatched")
	}
	if tr.Delta(id, "") {
		t.Fatal("empty")
	}
	if !tr.Delta(id, "output delta") {
		t.Fatal("missing output")
	}
	code := 1
	tr.End(id, "", Completed, &code, "repeated", "exit text")
	code = 0
	tr.End(id, Command, Completed, &code, "", "")
	tr.Delta(id, "too late")
	tr.End("third", Other, Unknown, &code, "only input", "only output")
	got := tr.Close()
	if tr.slots != nil {
		t.Fatal("wire identifiers retained after close")
	}
	want := Log{
		Items:   []Item{{1, Command, Failed, new(1)}, {2, Edit, Interrupted, nil}, {3, Other, Unknown, nil}},
		Scripts: map[int]string{1: "raw input"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	first := Item{Number: 1, Kind: Command, State: Running}
	if !reflect.DeepEqual(events, []Event{{Item: first, Input: "raw input"}, {Item: Item{2, Edit, Running, nil}, Input: "patch"}, {Item: first, Output: "output delta", Delta: true}, {Item: want.Items[0], Output: "exit text"}, {Item: want.Items[2], Input: "only input", Output: "only output"}, {Item: want.Items[1]}}) {
		t.Fatal(events)
	}
	b, _ := json.Marshal(got)
	for _, private := range []string{id, "output", "patch", "exit text", "only input", "only output", "duplicate", "repeated", "unknown id"} {
		if strings.Contains(string(b), private) {
			t.Fatal(string(b))
		}
	}
	*events[3].Item.ExitCode = 3
	*got.Items[0].ExitCode = 4
	got.Items[2].State = Failed
	got.Scripts[1] = "mutated"
	tr.Start("after", Read, "")
	tr.End(id, Command, Failed, nil, "", "")
	tr.Delta("second", "late")
	tr.Think("late thought")
	if !reflect.DeepEqual(tr.Close(), want) || len(events) != 6 {
		t.Fatal(events)
	}
}
func TestKindsStatesAndPrivacy(t *testing.T) {
	for _, k := range []Kind{Command, Read, Edit, Search, MCP, Delegate, Other} {
		for _, s := range []State{Completed, Failed, Declined, Unknown, Interrupted} {
			for _, code := range []*int{nil, new(0), new(5)} {
				count := 0
				tr := Trace{Observe: func(e Event) {
					count++
					if e.Input != "" || e.Output != "" || e.Truncated || e.Delta {
						t.Fatal(e)
					}
				}}
				tr.Start("x", k, "private")
				tr.Delta("x", "private")
				tr.End("x", k, s, code, "private", "private")
				want := Item{1, k, s, nil}
				if k == Command {
					want.ExitCode = code
					if code != nil && *code != 0 && s == Completed {
						want.State = Failed
					}
				}
				wantLog := Log{Items: []Item{want}}
				if k == Command {
					wantLog.Scripts = map[int]string{1: "private"}
				}
				if got := tr.Close(); !reflect.DeepEqual(got, wantLog) || count != 2 || tr.used != 0 || tr.deltas != 0 {
					t.Fatal(got, count, wantLog)
				}
			}
		}
	}
}
func TestLimits(t *testing.T) {
	tr := Trace{Details: true}
	tr.Start(strings.Repeat("a", 256), Command, "input")
	tr.Delta(strings.Repeat("a", 256), "x")
	if tr.deltas != 0 || tr.used != 0 {
		t.Fatal(tr)
	}
	for i := 1; i < 256; i++ {
		tr.Start(fmt.Sprint(i), Other, "")
	}
	if tr.log.Limited || len(tr.log.Items) != 256 {
		t.Fatal("capacity")
	}
	tr.Observe = func(e Event) {
		if e.Item.State == Running {
			t.Fatal("overflow emitted", e)
		}
	}
	tr.Start("overflow", Read, "")
	tr.End("1", "", Completed, nil, "", "")
	if log := tr.Close(); !log.Limited || len(log.Items) != 256 || log.Items[1].State != Completed {
		t.Fatal("bounded")
	}
	calls := 0
	tr = Trace{Details: true, Observe: func(e Event) {
		calls++
		if e.Output != "" && !e.Delta {
			t.Fatal(e)
		}
	}}
	tr.Start("a", Command, "")
	for range 1025 {
		tr.Delta("a", "x")
	}
	if calls != 1025 || tr.used != 1024 {
		t.Fatal(calls, tr.used)
	}
	var last Event
	tr = Trace{Details: true, Observe: func(e Event) { last = e }}
	// Non-command input is still capped at MaxDetail on a rune boundary,
	// without consuming the output-only MaxTraffic budget.
	tr.Start("e", Edit, strings.Repeat("q", 4095)+"🍎")
	if len(last.Input) != 4095 || !last.Truncated || !utf8.ValidString(last.Input) || tr.used != 0 {
		t.Fatal(last, tr.used)
	}
	// Command input is not capped at MaxDetail and does not consume MaxTraffic.
	longCmd := strings.Repeat("q", 4095) + "🍎"
	tr.Start("x", Command, longCmd)
	if last.Input != longCmd || last.Truncated || tr.used != 0 {
		t.Fatal(last, tr.used)
	}
	longTool := strings.Repeat("a", 63) + "🍎"
	tr.StartNamed("named", Search, longTool, "")
	if last.Tool != strings.Repeat("a", 63) || !utf8.ValidString(last.Tool) {
		t.Fatalf("clipped tool = %q", last.Tool)
	}
	tr.EndNamed("named", Search, "", Completed, nil, "", "")
	if last.Tool != strings.Repeat("a", 63) {
		t.Fatalf("end tool = %q", last.Tool)
	}
	for range 15 {
		tr.Delta("x", strings.Repeat("x", 4096))
		if len(last.Output) != 4096 || last.Truncated {
			t.Fatal(last)
		}
	}
	tr.Delta("x", strings.Repeat("x", 4095))
	if len(last.Output) != 4095 || last.Truncated || tr.used != 65535 {
		t.Fatal(last, tr.used)
	}
	tr.Delta("x", "ab")
	if last.Output != "a" || !last.Truncated || tr.used != 65536 {
		t.Fatal(last, tr.used)
	}
	tr.Delta("x", "b")
	if last.Output != "a" || tr.deltas != 17 {
		t.Fatal(last, tr.deltas)
	}
	tr.End("x", Command, Completed, nil, "", "end")
	if last.Output != "" || !last.Truncated || last.Item.State != Completed {
		t.Fatal(last)
	}
}

func TestClipExactAndPartialRune(t *testing.T) {
	for _, tc := range []struct {
		input      string
		room, want int
	}{
		{strings.Repeat("a", 4097), 65536, 4096},
		{"語", 1, 0}, {"語", 2, 0}, {"語", 3, 3}, {"a語", 2, 1},
		{"\x80\x80", 1, 0},
	} {
		tr := Trace{used: 65536 - tc.room}
		v, cut := tr.clip(tc.input)
		if v != tc.input[:tc.want] || cut != (tc.want < len(tc.input)) || tr.used != 65536-tc.room+tc.want {
			t.Fatal(tc, v, cut, tr.used)
		}
	}
}

func TestLifecycleProperty(t *testing.T) {
	testprop.Config{Cases: 1000}.Check(t, func(seq []byte) bool {
		var got Trace
		states := map[string]State{}
		var order []string
		for _, n := range seq {
			key := fmt.Sprint(n % 16)
			state, seen := states[key]
			if !seen {
				order = append(order, key)
				state = Running
			}
			if n%3 == 0 {
				got.Start(key, Read, "")
			} else {
				final := Completed
				if n%3 == 2 {
					final = Failed
				}
				got.End(key, Read, final, nil, "", "")
				if state == Running {
					state = final
				}
			}
			states[key] = state
		}
		log := got.Close()
		if len(log.Items) != len(order) || log.Limited {
			return false
		}
		for n, key := range order {
			want := states[key]
			if want == Running {
				want = Interrupted
			}
			if log.Items[n] != (Item{n + 1, Read, want, nil}) {
				return false
			}
		}
		return true
	})
}

func TestScriptsCapturedByteForByteAndFromEnd(t *testing.T) {
	multi := "set -eu\ncat <<'EOF'\n  line 2 <tag> & \"quoted\"\nEOF\n"
	// Details=false, Observe=nil still records full scripts.
	var tr Trace
	tr.StartNamed("c1", Command, "Bash", multi)
	tr.EndNamed("c1", Command, "Bash", Completed, new(0), "ignored-end", "ignored-out")
	// Whitespace-only input is not stored.
	tr.StartNamed("c2", Command, "Bash", "   \n\t  ")
	tr.EndNamed("c2", Command, "Bash", Completed, new(0), "  ", "")
	// End-only command (first event seen).
	tr.EndNamed("c3", Command, "PowerShell", Completed, new(0), "Get-ChildItem -Force", "")
	// Start had empty input, End supplies the script.
	tr.StartNamed("c4", Command, "Bash", "")
	tr.EndNamed("c4", Command, "Bash", Completed, new(0), "git status --short", "")

	log := tr.Close()
	wantScripts := map[int]string{
		1: multi,
		3: "Get-ChildItem -Force",
		4: "git status --short",
	}
	if !reflect.DeepEqual(log.Scripts, wantScripts) {
		t.Fatalf("scripts = %#v, want %#v", log.Scripts, wantScripts)
	}
	if log.Headings[2] != (Heading{Tool: "Bash"}) || log.Headings[3] != (Heading{Tool: "PowerShell"}) || log.Headings[4] != (Heading{Tool: "Bash", Subject: "git status"}) {
		t.Fatalf("headings = %#v", log.Headings)
	}
}

func TestLiveCommandInputSurvivesExhaustedOutputTraffic(t *testing.T) {
	var events []Event
	tr := Trace{Details: true, Observe: func(e Event) { events = append(events, e) }}
	tr.Start("noisy", Command, "yes")
	for range 16 {
		if !tr.Delta("noisy", strings.Repeat("o", 4096)) {
			t.Fatal("expected output delta before MaxTraffic")
		}
	}
	if tr.used != MaxTraffic {
		t.Fatalf("used = %d, want %d", tr.used, MaxTraffic)
	}
	bigScript := "echo start\n" + strings.Repeat("x", 5000) + "\necho end"
	tr.StartNamed("after", Command, "Bash", bigScript)
	got := events[len(events)-1]
	if got.Input != bigScript || got.Truncated || got.Subject != "" {
		t.Fatalf("command input cut after 64 KiB output: len=%d truncated=%v subject=%q", len(got.Input), got.Truncated, got.Subject)
	}
	// Non-command input is still capped at MaxDetail, not cut to zero by MaxTraffic.
	tr.Start("edit", Edit, strings.Repeat("p", 5000))
	gotEdit := events[len(events)-1]
	if len(gotEdit.Input) != MaxDetail || !gotEdit.Truncated {
		t.Fatalf("edit input = len %d truncated=%v", len(gotEdit.Input), gotEdit.Truncated)
	}
}

func TestThoughtsMergeOrderAndTrailing(t *testing.T) {
	var tr Trace
	// Leading whitespace-only thought before any call is dropped.
	tr.Think("  \n\t ")
	tr.Start("c1", Command, "pwd")
	// Multiple consecutive deltas merge into one thought with After=1, even across End.
	tr.Think("first ")
	tr.Think("part")
	tr.End("c1", Command, Completed, new(0), "", "out")
	tr.Think(" and more")
	// Duplicate Start does not split the pending thought.
	tr.Start("c1", Command, "dup")
	tr.Think("!")
	tr.Start("c2", Read, "main.go")
	// Whitespace-only between c2 and c3 is dropped.
	tr.Think("\n   \n")
	tr.End("c3", Edit, Completed, nil, "main.go", "")
	// Trailing thought flushed by Close with After=3.
	tr.Think("trailing ")
	tr.Think("thought")

	log := tr.Close()
	want := []Thought{
		{After: 1, Text: "first part and more!"},
		{After: 3, Text: "trailing thought"},
	}
	if !reflect.DeepEqual(log.Thoughts, want) {
		t.Fatalf("thoughts = %#v, want %#v", log.Thoughts, want)
	}
	if log.Clipped {
		t.Fatal("unexpected Clipped")
	}

	// Pre-call thought gets After=0.
	var tr2 Trace
	tr2.Think("before ")
	tr2.Think("all")
	tr2.Start("c1", Read, "a.go")
	log2 := tr2.Close()
	if !reflect.DeepEqual(log2.Thoughts, []Thought{{After: 0, Text: "before all"}}) {
		t.Fatalf("thoughts2 = %#v", log2.Thoughts)
	}

	// Clone deep-copies Thoughts and Scripts; Close after Think is a no-op.
	clone := log.Clone()
	clone.Thoughts[0].Text = "mutated"
	clone.Scripts[1] = "mutated"
	if log.Thoughts[0].Text != "first part and more!" || log.Scripts[1] != "pwd" {
		t.Fatalf("Clone did not isolate: %#v", log)
	}
	tr.Think("after close")
	if !reflect.DeepEqual(tr.Close(), log) {
		t.Fatal("Think after Close mutated log")
	}
}

func TestHistoryBudgetsRespectJSONEncodedSizeAndRuneBoundaries(t *testing.T) {
	// Verify jsonRuneSize matches encoding/json for ASCII, HTML-escaped, control,
	// line separators, multi-byte runes and invalid UTF-8 bytes.
	samples := []string{
		"plain ascii",
		`quotes " and \ slashes`,
		"tabs\tand\nnewlines\r\x00\x01\x1f",
		"<script>&</script>",
		"sep\u2028and\u2029",
		"日本語🍎",
		"bad\xff\x80utf8",
	}
	for _, s := range samples {
		encoded, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		got, used, clipped := fitJSON(s, len(encoded)+10)
		if got != s || clipped || used < len(encoded) {
			t.Fatalf("sample %q: got=%q used=%d encoded=%d clipped=%v", s, got, used, len(encoded), clipped)
		}
	}

	// Scripts budget with '<' (each escapes to 6 bytes in JSON) and multi-byte runes.
	t.Run("scripts_html_and_utf8", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"angle_brackets", strings.Repeat("<", MaxHistory/2)},
			{"multibyte_runes", strings.Repeat("語🍎", MaxHistory/4)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var events []Event
				tr := Trace{Details: true, Observe: func(e Event) { events = append(events, e) }}
				tr.StartNamed("c1", Command, "Bash", tc.body)
				tr.StartNamed("c2", Command, "Bash", "git status")
				log := tr.Close()
				if !log.Clipped {
					t.Fatal("expected Clipped")
				}
				s := log.Scripts[1]
				if s == "" || !utf8.ValidString(s) || len(s) >= len(tc.body) {
					t.Fatalf("unexpected clipped script len=%d valid=%v", len(s), utf8.ValidString(s))
				}
				b, _ := json.Marshal(s)
				if len(b) > MaxHistory {
					t.Fatalf("encoded script size %d exceeds MaxHistory %d", len(b), MaxHistory)
				}
				if _, ok := log.Scripts[2]; ok {
					t.Fatal("expected second script to be dropped once budget is spent")
				}
				if events[0].Input != s || !events[0].Truncated {
					t.Fatalf("event 0 = %+v", events[0])
				}
				if events[1].Input != "" || events[1].Subject != "git status" || !events[1].Truncated {
					t.Fatalf("event 1 = %+v", events[1])
				}
				// Thoughts still have their own independent MaxHistory budget.
				var trBoth Trace
				trBoth.Start("c1", Command, tc.body)
				trBoth.Think("still recorded")
				both := trBoth.Close()
				if !both.Clipped || len(both.Thoughts) != 1 || both.Thoughts[0].Text != "still recorded" {
					t.Fatalf("scripts budget interfered with thoughts: %#v", both.Thoughts)
				}
			})
		}
	})

	// Thoughts budget with small deltas of '<' and multi-byte runes.
	t.Run("thoughts_html_and_utf8", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			chunk string
			reps  int
		}{
			{"angle_brackets", "<<<<<", MaxHistory / 10},
			{"multibyte_runes", "日本語🍎", MaxHistory / 8},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var tr Trace
				for range tc.reps {
					tr.Think(tc.chunk)
				}
				tr.Start("c1", Command, "echo ok")
				tr.Think("dropped after budget spent")
				log := tr.Close()
				if !log.Clipped || len(log.Thoughts) != 1 {
					t.Fatalf("clipped=%v thoughts=%d", log.Clipped, len(log.Thoughts))
				}
				th := log.Thoughts[0].Text
				if th == "" || !utf8.ValidString(th) {
					t.Fatalf("invalid clipped thought len=%d", len(th))
				}
				b, _ := json.Marshal(th)
				if len(b) > MaxHistory {
					t.Fatalf("encoded thought size %d exceeds MaxHistory %d", len(b), MaxHistory)
				}
				// Scripts still have their own independent budget.
				if log.Scripts[1] != "echo ok" {
					t.Fatalf("thoughts budget interfered with scripts: %#v", log.Scripts)
				}
			})
		}
	})

	// Edge cases: tiny remaining budget (< 2 bytes or < 6 bytes for '<') and huge whitespace.
	t.Run("budget_edge_cases", func(t *testing.T) {
		// Huge whitespace-only thought does not consume budget or clip.
		var tr Trace
		tr.Think(strings.Repeat(" ", MaxHistory+100))
		tr.Start("c1", Read, "a.go")
		tr.Think("real thought")
		log := tr.Close()
		if log.Clipped || !reflect.DeepEqual(log.Thoughts, []Thought{{After: 1, Text: "real thought"}}) {
			t.Fatalf("whitespace thought interfered: %#v", log)
		}

		// Remaining thought budget < 2 bytes sets Clipped without storing empty thought.
		tr2 := Trace{thoughtsUsed: MaxHistory - 1}
		tr2.Think("hello")
		log2 := tr2.Close()
		if !log2.Clipped || len(log2.Thoughts) != 0 {
			t.Fatalf("log2 = %#v", log2)
		}

		// Remaining thought budget allows 3 bytes, '<' needs 6 -> Clipped, no empty thought.
		tr3 := Trace{thoughtsUsed: MaxHistory - 5}
		tr3.Think("<")
		log3 := tr3.Close()
		if !log3.Clipped || len(log3.Thoughts) != 0 {
			t.Fatalf("log3 = %#v", log3)
		}

		// Remaining script budget < 2 bytes sets Clipped without storing empty script.
		tr4 := Trace{scriptsUsed: MaxHistory - 1}
		tr4.Start("c1", Command, "ls")
		log4 := tr4.Close()
		if !log4.Clipped || len(log4.Scripts) != 0 {
			t.Fatalf("log4 = %#v", log4)
		}
	})
}

func TestOldLogJSONWithoutNewFieldsLoads(t *testing.T) {
	raw := `{"items":[{"number":1,"kind":"command","state":"completed","exit_code":0}],"headings":{"1":{"tool":"Bash","subject":"git status"}}}`
	var log Log
	if err := json.Unmarshal([]byte(raw), &log); err != nil {
		t.Fatal(err)
	}
	want := Log{
		Items:    []Item{{Number: 1, Kind: Command, State: Completed, ExitCode: new(0)}},
		Headings: map[int]Heading{1: {Tool: "Bash", Subject: "git status"}},
	}
	if !reflect.DeepEqual(log, want) {
		t.Fatalf("got %#v, want %#v", log, want)
	}
	if log.Scripts != nil || log.Thoughts != nil || log.Clipped {
		t.Fatalf("unexpected new fields populated: %#v", log)
	}
}

func TestThoughtsStaySeparateAroundCallsPastTheLimit(t *testing.T) {
	var tr Trace
	for i := range MaxCalls {
		tr.Start(fmt.Sprint(i), Read, "")
	}
	tr.Think("before")
	tr.Start("past", Read, "")
	tr.Think("after")
	log := tr.Close()
	if want := []Thought{{After: MaxCalls, Text: "before"}, {After: MaxCalls, Text: "after"}}; !log.Limited || !slices.Equal(log.Thoughts, want) {
		t.Fatalf("%+v", log.Thoughts)
	}
}

func TestNarrationIsRecordedApartFromReasoning(t *testing.T) {
	var tr Trace
	tr.Think("why")
	tr.Narrate("next: tests\n")
	tr.Narrate(" \n")
	tr.Think("more")
	tr.Start("a", Read, "")
	tr.Narrate("done")
	first := tr.Close()
	want := []Thought{{Text: "why"}, {Text: "next: tests\n", Narration: true}, {Text: "more"}, {After: 1, Text: "done", Narration: true}}
	if !slices.Equal(first.Thoughts, want) {
		t.Fatalf("%+v", first.Thoughts)
	}
	// A reconnected run keeps the marks.
	if got := (Log{Thoughts: []Thought{{Text: "lost"}}}).Append(first).Thoughts; !slices.Equal(got[1:], want) {
		t.Fatalf("%+v", got)
	}
	var full Trace
	full.Think(strings.Repeat("x", MaxHistory+1))
	full.Narrate("dropped")
	if got := full.Close(); len(got.Thoughts) != 1 || got.Thoughts[0].Narration || !got.Clipped {
		t.Fatalf("%d thoughts", len(got.Thoughts))
	}
}

func TestWithoutVerbatimKeepsTheOriginalAndDerivedRecord(t *testing.T) {
	var tr Trace
	tr.Think("reasoning")
	tr.StartNamed("a", Command, "Bash", "git diff -- secret")
	log := tr.Close()
	log.Clipped = true
	got := log.WithoutVerbatim()
	if got.Scripts != nil || got.Thoughts != nil || got.Clipped || len(got.Items) != 1 || got.Headings[1].Subject != "git diff" {
		t.Fatalf("%+v", got)
	}
	if log.Scripts[1] != "git diff -- secret" || len(log.Thoughts) != 1 || !log.Clipped {
		t.Fatalf("original changed: %+v", log)
	}
}

func TestAppendContinuesNumbersWithinTheLimits(t *testing.T) {
	first := Log{
		Items:    []Item{{Number: 1, Kind: Command, State: Interrupted}},
		Headings: map[int]Heading{1: {Tool: "Bash"}},
		Scripts:  map[int]string{1: "ls"},
		Thoughts: []Thought{{After: 0, Text: "plan"}},
	}
	next := Log{
		Items:    []Item{{Number: 1, Kind: Command, State: Completed}, {Number: 2, Kind: Read, State: Completed}},
		Headings: map[int]Heading{1: {Tool: "Bash"}, 2: {Tool: "Read"}},
		Scripts:  map[int]string{1: "pwd"},
		Thoughts: []Thought{{After: 1, Text: "check"}},
	}
	got := first.Append(next)
	if len(got.Items) != 3 || got.Items[2].Number != 3 || got.Headings[3].Tool != "Read" || got.Scripts[2] != "pwd" || got.Thoughts[1] != (Thought{After: 2, Text: "check"}) || got.Limited || got.Clipped {
		t.Fatalf("%+v", got)
	}
	if len(first.Items) != 1 || len(first.Scripts) != 1 || next.Items[0].Number != 1 {
		t.Fatal("changed an input", first, next)
	}
	if got := (Log{}).Append(next); got.Items[0].Number != 1 || got.Scripts[1] != "pwd" || got.Headings[2].Tool != "Read" {
		t.Fatalf("%+v", got)
	}

	var full Log
	for i := range MaxCalls - 1 {
		full.Items = append(full.Items, Item{Number: i + 1, Kind: Read, State: Completed})
	}
	full.Scripts = map[int]string{1: strings.Repeat("x", MaxHistory-4)}
	got = full.Append(next)
	if len(got.Items) != MaxCalls || !got.Limited || !got.Clipped || got.Scripts[MaxCalls] != "" {
		t.Fatal(len(got.Items), got.Limited, got.Clipped, got.Scripts[MaxCalls])
	}
}

func TestAppendBudgetsOnlyWhatItStores(t *testing.T) {
	script := strings.Repeat("x", MaxHistory-2)
	prev := Log{Items: []Item{{Number: 1, Kind: Read, State: Completed}}}
	next := Log{Items: []Item{{Number: 1, Kind: Read, State: Completed}, {Number: 2, Kind: Command, State: Completed}}, Scripts: map[int]string{2: script}}
	if got := prev.Append(next); got.Scripts[3] != script || got.Clipped {
		t.Fatal("charged calls without a script", len(got.Scripts[3]), got.Clipped)
	}
	var many Log
	for range MaxHistory / 40 {
		many.Thoughts = append(many.Thoughts, Thought{Text: "abcdef"})
	}
	got := many.Append(many).Append(many)
	data, err := json.Marshal(got.Thoughts)
	if err != nil || !got.Clipped || len(data) > MaxHistory+4096 {
		t.Fatal(len(data), got.Clipped, err)
	}
}

func TestReconnectingIsOnlyTheLiveNotice(t *testing.T) {
	if !Reconnecting("").Reconnecting() {
		t.Fatal("not recognized")
	}
	for _, e := range []Event{{Tool: "reconnect", Item: Item{Kind: Other}}, {Tool: "reconnect", Delta: true, Item: Item{Kind: MCP}}, {Delta: true, Item: Item{Kind: Other}}} {
		if e.Reconnecting() {
			t.Fatal(e)
		}
	}
}
