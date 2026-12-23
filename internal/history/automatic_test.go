package history

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestAutomaticIndexExactBytes(t *testing.T) {
	notes := map[string]string{"a": "one", "c": "two", "含<&>\n": "three"}
	want := &NoteIndex{Total: 3, Names: []string{"a", "c", "含<&>\n"}}
	encoded, _ := json.Marshal(Snapshot{Index: want})
	for _, size := range []int{len(encoded), len(encoded) + 1, 2048} {
		if got := noteIndex(notes, size); !reflect.DeepEqual(got, want) {
			t.Fatal(size, got)
		}
	}
	if got := noteIndex(notes, len(encoded)-1); !reflect.DeepEqual(got, &NoteIndex{Total: 3, Names: []string{"a", "c"}}) {
		t.Fatal(got)
	}
	size, _ := json.Marshal(Snapshot{Index: &NoteIndex{Total: 3}})
	if noteIndex(notes, len(size)-1) != nil || !reflect.DeepEqual(noteIndex(notes, len(size)), &NoteIndex{Total: 3}) {
		t.Fatal("index envelope")
	}
	huge := map[string]string{strings.Repeat("<", 128): "a", "m": "b"}
	if got := noteIndex(huge, len(size)+len(`,"names":["m"]`)); !slices.Equal(got.Names, []string{"m"}) {
		t.Fatal(got)
	}
}

func TestAutomaticMemoryPlanning(t *testing.T) {
	notes := map[string]string{"decision": strings.Repeat("a", 132)}
	short := []Exchange{{User: "latest", Assistant: "finished"}}
	encoded, _ := json.Marshal(Snapshot{Memory: notes})
	n := len(encoded) * 4
	full, err := ForAutomatic("p", short, notes, nil, 0, n)
	if err != nil || full.DeferredNotes != 0 || !strings.Contains(full.Context, notes["decision"]) {
		t.Fatal(full, err)
	}
	small, err := ForAutomatic("p", short, notes, nil, 0, n-1)
	if err != nil || small.DeferredNotes != 1 || strings.Contains(small.Context, notes["decision"]) || !strings.Contains(small.Context, "project_note_index") {
		t.Fatal(small, err)
	}
	global := map[string]string{"all": "retained"}
	for _, turns := range [][]Exchange{nil, short} {
		got, err := ForAutomatic("p", turns, nil, global, 0, 0)
		want, e := ForTurn("p", turns, nil, global, 0, 0)
		if err != nil || e != nil || got != want {
			t.Fatal(got, want, err, e)
		}
	}
	// The full latest exchange wins, even if the index would displace it by one byte.
	large := []Exchange{{User: "key", Assistant: strings.Repeat("z", 1100)}}
	only, _ := ForTurn("p", large, nil, global, 0, 0)
	actual, err := ForAutomatic("p", large, notes, global, 0, len(only.Context))
	only.DeferredNotes = 1
	if err != nil || only != actual {
		t.Fatal(actual, err)
	}
	auto, err := ForAutomatic("p", large, notes, global, 0, 1024)
	if err != nil || !auto.Excerpt || auto.DeferredNotes != 1 || !strings.Contains(auto.Context, "project_note_index") {
		t.Fatal(auto, err)
	}
	global["all"] = strings.Repeat("q", 940)
	auto, err = ForAutomatic("p", large, notes, global, 0, 1024)
	if err != nil || auto.Excerpt || auto.DeferredNotes != 1 || strings.Contains(auto.Context, "project_note_index") {
		t.Fatal(auto, err)
	}
	global["all"] = strings.Repeat("q", 1100)
	if got, err := ForAutomatic("p", large, notes, global, 0, 1024); err != ErrBudget || got != (Handoff{}) {
		t.Fatal(got, err)
	}
	if v, err := ForAutomatic("p", nil, notes, nil, 2, 0); v != (Handoff{DeferredNotes: 1}) || err != nil {
		t.Fatal(v, err)
	}
}

func TestAutomaticLongIndexYieldsToLatestExchange(t *testing.T) {
	for _, tc := range []struct{ budget, global, first, latest, notes, name int }{
		{1024, 600, 350, 200, 1, 100},
		{16000, 1, 10, 13000, 100, 40},
	} {
		notes := map[string]string{}
		for i := range tc.notes {
			notes[fmt.Sprintf("%0*d", tc.name, i)] = strings.Repeat("b", 200)
		}
		turns := []Exchange{
			{User: strings.Repeat("f", tc.first), Assistant: "ok", Outcome: "completed"},
			{User: "last", Assistant: strings.Repeat("z", tc.latest), Outcome: "completed"},
		}
		h, err := ForAutomatic("p", turns, notes, map[string]string{"g": strings.Repeat("g", tc.global)}, 0, tc.budget)
		var got Snapshot
		if err != nil || json.Unmarshal([]byte(h.Context), &got) != nil || !reflect.DeepEqual(got.Recent, turns[1:]) || got.Index == nil || got.Index.Total != tc.notes {
			t.Fatalf("budget %d: %v %s", tc.budget, err, h.Context)
		}
	}
}

func TestAutomaticIndexNeverCrowdsOutTheOnlyUsableExcerpt(t *testing.T) {
	global := map[string]string{"shared": strings.Repeat("s", 650)}
	turns := []Exchange{{User: "last", Assistant: strings.Repeat("x", 4096), Outcome: "completed"}}
	emptyExcerpt := Snapshot{Global: global, Omitted: 1, Excerpt: &Excerpt{Outcome: "completed", User: Fragment{Missing: 4}, Assistant: Fragment{Missing: 4096}}}
	raw, _ := json.Marshal(emptyExcerpt)
	limit := len(raw) + 256
	want, err := ForTurn("q", turns, nil, global, 0, limit)
	if err != nil || !want.Excerpt {
		t.Fatal(err, want)
	}
	want.DeferredNotes = 1
	got, err := ForAutomatic("q", turns, map[string]string{"p": "note"}, global, 0, limit)
	if err != nil || got != want {
		t.Fatal(err, got)
	}
}

func TestNoProjectNotesNeedsNoIndexEvenForExcerpts(t *testing.T) {
	turns := []Exchange{{User: "latest", Assistant: strings.Repeat("x", 4096)}}
	global := map[string]string{"shared": "preserve me"}
	want, err := ForTurn("q", turns, nil, global, 0, 1024)
	if err != nil || !want.Excerpt {
		t.Fatal(err, want)
	}
	for _, notes := range []map[string]string{nil, {}} {
		got, err := ForAutomatic("q", turns, notes, global, 0, 1024)
		if err != nil || got != want {
			t.Fatal(err, got)
		}
	}
}

func TestAutomaticDoesNotEvictLatestProperty(t *testing.T) {
	testprop.Config{Cases: 200}.Check(t, func(a, b, c uint16) bool {
		notes := map[string]string{}
		for i := 0; i < int(a)%24+1; i++ {
			notes[fmt.Sprintf("ノート%02d&", i)] = strings.Repeat("x<", int(b)%120+1)
		}
		global := map[string]string{"shared": "yes"}
		turns := []Exchange{{User: "first", Assistant: strings.Repeat("a", int(c)%1024)}, {User: "last", Assistant: strings.Repeat("会", int(a)%800)}}
		limit := MinBytes + int(b)%3072
		got, err := ForAutomatic("p", turns, notes, global, 0, limit)
		bare, e := ForTurn("p", turns, nil, global, 0, limit)
		var out Snapshot
		if err != nil || e != nil || len(got.Context) > limit || json.Unmarshal([]byte(got.Context), &out) != nil || !maps.Equal(out.Global, global) {
			return false
		}
		if !bare.Excerpt && !reflect.DeepEqual(out.Recent, turns[1:]) {
			return false
		}
		if got.DeferredNotes == 0 {
			return maps.Equal(out.Memory, notes) && out.Index == nil
		}
		if got.DeferredNotes != len(notes) || out.Memory != nil {
			return false
		}
		if out.Index != nil {
			data, _ := json.Marshal(Snapshot{Index: out.Index})
			if out.Index.Total != len(notes) || !slices.IsSorted(out.Index.Names) || len(data) > min(4096, limit/4) {
				return false
			}
			for _, k := range out.Index.Names {
				if notes[k] == "" {
					return false
				}
			}
		}
		return true
	})
}

func TestAutomaticIndexRespectsBothCeilings(t *testing.T) {
	for _, tc := range []struct{ budget, ceiling int }{{8192, 2048}, {16384, 4096}, {64000, 4096}} {
		for _, over := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("budget_%d/index_%d", tc.budget, tc.ceiling+over), func(t *testing.T) {
				names := make([]string, 40)
				for i := range names {
					names[i] = fmt.Sprintf("%02d", i)
				}
				empty, _ := json.Marshal(Snapshot{Index: &NoteIndex{Total: len(names), Names: names}})
				padding := tc.ceiling + over - len(empty)
				notes := make(map[string]string, len(names))
				for i := range names {
					size := padding / (len(names) - i)
					padding -= size
					names[i] += strings.Repeat("n", size)
					if len(names[i]) > 128 {
						t.Fatal("name outside the allowed range")
					}
					notes[names[i]] = strings.Repeat("b", 1300)
				}
				h, err := ForAutomatic("prompt", nil, notes, nil, 0, tc.budget)
				var got Snapshot
				if err != nil || h.DeferredNotes != len(names) || json.Unmarshal([]byte(h.Context), &got) != nil || got.Index == nil || got.Index.Total != len(names) {
					t.Fatal(err, h)
				}
				if over > 0 {
					names = names[:len(names)-1]
				}
				if !slices.Equal(got.Index.Names, names) || len(h.Context) > tc.ceiling {
					t.Fatalf("included %d names in %d bytes, want %d names within %d", len(got.Index.Names), len(h.Context), len(names), tc.ceiling)
				}
			})
		}
	}
}
