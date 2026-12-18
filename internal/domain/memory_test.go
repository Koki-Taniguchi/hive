package domain

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestMemoryChangeBoundaries(t *testing.T) {
	m := Memory{Project: GlobalMemory}
	body := "本文"
	by := Author{Thread: "t", Provider: "b", Run: "a", At: time.Unix(1, 0)}
	for _, key := range []string{"", " ", "x\n", "\x1b", "x\t", "\xff", strings.Repeat("k", 129)} {
		if _, err := m.Change(key, &body, by, false); err == nil {
			t.Fatal(key)
		}
	}
	key := strings.Repeat("k", 128)
	for _, v := range []string{"", "\n", "\xff", strings.Repeat("a", 8192-127)} {
		if _, err := m.Change(key, &v, by, false); err == nil {
			t.Fatal(len(v))
		}
	}
	full := strings.Repeat("a", 8192-128)
	if next, err := m.Change(key, &full, by, false); err != nil || next.Notes[key] != full {
		t.Fatal(err)
	}
	for i := range 128 {
		next, err := m.Change(fmt.Sprint(i), &body, by, false)
		if err != nil {
			t.Fatal(err)
		}
		m = next
	}
	if _, err := m.Change("129", &body, by, false); err == nil {
		t.Fatal("129 keys")
	}
	if _, err := m.Change("unknown", nil, by, false); !errors.Is(err, ErrNoteMissing) {
		t.Fatal(err)
	}
	if _, err := m.Change("", &body, by, true); err == nil {
		t.Fatal("undo payload")
	}
	if _, err := m.Change("k", nil, by, true); err == nil {
		t.Fatal("undo name")
	}
}

func TestMemorySelectionAndLegacyUndo(t *testing.T) {
	m := Memory{Project: "/app", Revision: 2, Notes: map[string]string{"Foo": "Test A", "bar": "Test B", "z": "旧"}}
	stamp := Author{Provider: "codex", Thread: "t", Run: "r"}
	v := "New text"
	a, err := m.Change("z", &v, stamp, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, query string
		n           int
	}{{"", "test", 2}, {"", "FoO", 1}, {"", "旧", 0}, {"z", "", 1}, {"Foo", "b", 0}, {"", "", 3}} {
		got, err := a.Select(tt.name, tt.query)
		if err != nil || len(got.Notes) != tt.n || got.Revision != 3 || got.Project != "/app" || got.Previous.Name != "" {
			t.Fatal(tt, got, err)
		}
		_, included := got.Notes["z"]
		if included != (got.Authors["z"] == stamp) {
			t.Fatal(got)
		}
	}
	if _, err := m.Select("absent", ""); !errors.Is(err, ErrNoteMissing) {
		t.Fatal(err)
	}
	restored, err := a.Change("", nil, Author{}, true)
	if err != nil || len(restored.Authors) != 0 || !maps.Equal(restored.Notes, m.Notes) {
		t.Fatal(restored, err)
	}
}

func TestEditThenUndoProperty(t *testing.T) {
	prop := func(seed uint64, remove bool) bool {
		mp := Memory{Project: "/p", Revision: seed >> 2}
		key := "k"
		v := fmt.Sprintf("%x", seed)
		by := Author{Provider: "pi", Thread: "a"}
		cur, err := mp.Change(key, &v, by, false)
		if err != nil || len(mp.Notes) != 0 {
			return false
		}
		empty, err := cur.Change("", nil, Author{}, true)
		if err != nil || len(empty.Notes) != 0 || len(empty.Authors) != 0 {
			return false
		}
		newBody := "next"
		p := &newBody
		if remove {
			p = nil
		}
		next, err := cur.Change(key, p, Author{Provider: "other"}, false)
		if err != nil || cur.Notes[key] != v || cur.Authors[key] != by {
			return false
		}
		undo, err := next.Change("", nil, Author{}, true)
		if err != nil || undo.Revision != mp.Revision+3 || !maps.Equal(undo.Notes, cur.Notes) || !maps.Equal(undo.Authors, cur.Authors) {
			return false
		}
		_, err = undo.Change("", nil, Author{}, true)
		return err != nil
	}
	testprop.Config{Cases: 100}.Check(t, prop)
}

func TestMemorySizeLimitCountsAllKeysAndValues(t *testing.T) {
	m := Memory{Notes: map[string]string{"a": strings.Repeat("x", 4095)}}
	body := strings.Repeat("y", 4095)
	full, err := m.Change("b", &body, Author{}, false)
	if err != nil || len(full.Notes) != 2 {
		t.Fatal(err)
	}
	body += "z"
	if _, err := full.Change("b", &body, Author{}, false); err == nil {
		t.Fatal("accepted 8193 bytes")
	}
}

func TestSelectingMemoryPreservesOnlyMatchingAuthors(t *testing.T) {
	a, b := Author{Provider: "codex"}, Author{Provider: "pi"}
	original := Memory{Notes: map[string]string{"a": "red", "b": "blue"}, Authors: map[string]Author{"a": a, "b": b}}
	green := "green"
	changed, err := original.Change("b", &green, b, false)
	if err != nil || !maps.Equal(changed.Authors, original.Authors) {
		t.Fatal(changed.Authors, err)
	}
	for _, test := range []struct {
		name, query, key string
		by               Author
	}{{"a", "", "a", a}, {"", "green", "b", b}} {
		got, err := changed.Select(test.name, test.query)
		if err != nil || !maps.Equal(got.Authors, map[string]Author{test.key: test.by}) || !maps.Equal(got.Notes, map[string]string{test.key: changed.Notes[test.key]}) {
			t.Fatal(test, got, err)
		}
	}
}

func TestNamedMemoryStillAppliesQueryAndOmitsOtherAuthors(t *testing.T) {
	m := Memory{Notes: map[string]string{"One": "A shared fact", "Two": "Another shared fact"},
		Authors: map[string]Author{"One": {Provider: "pi"}, "Two": {Provider: "codex"}, "gone": {Thread: "archived"}}}
	for _, q := range []string{"", "oNe", "SHARED"} {
		got, err := m.Select("One", q)
		if err != nil || !maps.Equal(got.Notes, map[string]string{"One": m.Notes["One"]}) ||
			!maps.Equal(got.Authors, map[string]Author{"One": m.Authors["One"]}) {
			t.Fatal(q, got, err)
		}
	}
	if v, err := m.Select("One", "another"); err != nil || len(v.Notes) != 0 || len(v.Authors) != 0 {
		t.Fatal(v, err)
	}
	if _, err := m.Select("one", "shared"); !errors.Is(err, ErrNoteMissing) {
		t.Fatal("exact names must preserve case", err)
	}
}

func TestLegacyNotesDoNotAcquireSyntheticAuthors(t *testing.T) {
	m := Memory{Notes: map[string]string{"imported": "body"}}
	got, err := m.Select("imported", "")
	if err != nil || len(got.Authors) != 0 || got.Notes["imported"] != "body" {
		t.Fatal(got, err)
	}
}

func TestUndoWithNoPreviousEditExplainsTheFailure(t *testing.T) {
	if _, err := (Memory{}).Change("", nil, Author{}, true); err == nil || !strings.Contains(err.Error(), "undo") {
		t.Fatal(err)
	}
}
