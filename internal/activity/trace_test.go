package activity

import (
	"encoding/json"
	"fmt"
	"reflect"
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
	want := Log{Items: []Item{{1, Command, Failed, new(1)}, {2, Edit, Interrupted, nil}, {3, Other, Unknown, nil}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	first := Item{Number: 1, Kind: Command, State: Running}
	if !reflect.DeepEqual(events, []Event{{Item: first, Input: "raw input"}, {Item: Item{2, Edit, Running, nil}, Input: "patch"}, {Item: first, Output: "output delta", Delta: true}, {Item: want.Items[0], Output: "exit text"}, {Item: want.Items[2], Input: "only input", Output: "only output"}, {Item: want.Items[1]}}) {
		t.Fatal(events)
	}
	b, _ := json.Marshal(got)
	for _, private := range []string{id, "raw", "input", "output", "patch", "exit text", "unknown id"} {
		if strings.Contains(string(b), private) {
			t.Fatal(string(b))
		}
	}
	*events[3].Item.ExitCode = 3
	*got.Items[0].ExitCode = 4
	got.Items[2].State = Failed
	tr.Start("after", Read, "")
	tr.End(id, Command, Failed, nil, "", "")
	tr.Delta("second", "late")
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
				if got := tr.Close(); !reflect.DeepEqual(got, Log{Items: []Item{want}}) || count != 2 || tr.used != 0 || tr.deltas != 0 {
					t.Fatal(got, count, want)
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
	tr.Start("x", Command, strings.Repeat("q", 4095)+"🍎")
	if len(last.Input) != 4095 || !last.Truncated || !utf8.ValidString(last.Input) {
		t.Fatal(last)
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
	tr.Delta("x", "ab")
	if last.Output != "a" || !last.Truncated || tr.used != 65536 {
		t.Fatal(last, tr.used)
	}
	tr.Delta("x", "b")
	if last.Output != "a" || tr.deltas != 16 {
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
