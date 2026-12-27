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
	// Automated writers cannot overwrite or delete legacy notes without authors.
	if _, err := m.Change("z", &v, stamp, false); !errors.Is(err, ErrProtectedNote) {
		t.Fatal(err)
	}
	if _, err := m.Change("z", nil, stamp, false); !errors.Is(err, ErrProtectedNote) {
		t.Fatal(err)
	}
	// Explicit user edits still overwrite legacy notes, and undo restores them without synthetic authors.
	userEdited, err := m.Change("z", &v, Author{}, false)
	if err != nil {
		t.Fatal(err)
	}
	restoredLegacy, err := userEdited.Change("", nil, Author{}, true)
	if err != nil || len(restoredLegacy.Authors) != 0 || !maps.Equal(restoredLegacy.Notes, m.Notes) {
		t.Fatal(restoredLegacy, err)
	}
	// Automated writers can create new keys, and Select exposes only matching authors.
	a, err := m.Change("w", &v, stamp, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, query string
		n           int
	}{{"", "test", 2}, {"", "FoO", 1}, {"", "旧", 1}, {"w", "", 1}, {"Foo", "b", 0}, {"", "", 4}} {
		got, err := a.Select(tt.name, tt.query)
		if err != nil || len(got.Notes) != tt.n || got.Revision != 3 || got.Project != "/app" || got.Previous.Name != "" {
			t.Fatal(tt, got, err)
		}
		_, included := got.Notes["w"]
		if included != (got.Authors["w"] == stamp) {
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
	m := Memory{Project: GlobalMemory, Notes: map[string]string{"a": strings.Repeat("x", 4095)}}
	body := strings.Repeat("y", 4095)
	full, err := m.Change("b", &body, Author{}, false)
	if err != nil || len(full.Notes) != 2 || full.UsedBytes() != GlobalMemoryLimit || full.ByteLimit() != GlobalMemoryLimit {
		t.Fatal(full, err)
	}
	body += "z"
	if _, err := full.Change("b", &body, Author{}, false); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("accepted 8193 bytes in global scope: %v", err)
	} else {
		var mf MemoryFullError
		if !errors.As(err, &mf) || mf.Bytes != 8193 || mf.ByteLimit != 8192 || mf.Notes != 2 || mf.NoteLimit != 128 {
			t.Fatalf("unexpected MemoryFullError: %+v (%v)", mf, err)
		}
		wantErr := "notes would use 8193/8192 bytes and 2/128 entries in this scope"
		if err.Error() != wantErr {
			t.Fatalf("error %q, want %q", err.Error(), wantErr)
		}
	}
}

func TestProjectMemoryLimitAndOverLimitOperations(t *testing.T) {
	agentBy := Author{Provider: "codex", Thread: "t1", Run: "r1"}
	m := Memory{Project: "/app"}
	if m.ByteLimit() != ProjectMemoryLimit || m.UsedBytes() != 0 {
		t.Fatalf("project limit=%d used=%d", m.ByteLimit(), m.UsedBytes())
	}
	// Project scope accepts up to 128 KiB total (names + bodies).
	key := "a"
	atCap := strings.Repeat("x", ProjectMemoryLimit-len(key))
	full, err := m.Change(key, &atCap, agentBy, false)
	if err != nil || full.UsedBytes() != ProjectMemoryLimit {
		t.Fatalf("project 128 KiB write failed: %v (used=%d)", err, full.UsedBytes())
	}
	overCap := atCap + "y"
	if _, err := full.Change(key, &overCap, agentBy, false); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("accepted 131073 bytes in project scope: %v", err)
	} else {
		var mf MemoryFullError
		if !errors.As(err, &mf) || mf.Bytes != 131073 || mf.ByteLimit != 131072 || mf.Notes != 1 || mf.NoteLimit != 128 {
			t.Fatalf("unexpected MemoryFullError: %+v", mf)
		}
	}
	// 129th note fails with ErrMemoryFull carrying entry counts.
	many := Memory{Project: "/app"}
	tiny := "v"
	for i := range MaxMemoryNotes {
		many, err = many.Change(fmt.Sprint(i), &tiny, agentBy, false)
		if err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := many.Change("overflow", &tiny, agentBy, false); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("accepted 129 notes: %v", err)
	} else {
		var mf MemoryFullError
		if !errors.As(err, &mf) || mf.Notes != 129 || mf.NoteLimit != 128 || mf.ByteLimit != 131072 {
			t.Fatalf("unexpected MemoryFullError for count: %+v", mf)
		}
	}
	// Existing over-limit scope: deletes still work; writes that shrink but stay over limit still fail.
	oversized := Memory{
		Project: "/app",
		Notes: map[string]string{
			"big":   strings.Repeat("a", 80000),
			"other": strings.Repeat("b", 80000),
		},
		Authors: map[string]Author{"big": agentBy, "other": agentBy},
	}
	smaller := strings.Repeat("a", 60000)
	if _, err := oversized.Change("big", &smaller, agentBy, false); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("shrinking write still over limit must fail: %v", err)
	} else {
		var mf MemoryFullError
		if !errors.As(err, &mf) || mf.Bytes != 140008 || mf.ByteLimit != 131072 {
			t.Fatalf("unexpected MemoryFullError: %+v", mf)
		}
	}
	deleted, err := oversized.Change("big", nil, agentBy, false)
	if err != nil || len(deleted.Notes) != 1 || deleted.Notes["other"] == "" {
		t.Fatalf("over-limit delete failed: %v", err)
	}
	// Deleting a note when remaining entries still exceed the limit must also succeed.
	stillOver := Memory{
		Project: "/app",
		Notes: map[string]string{
			"big":   strings.Repeat("a", 80000),
			"other": strings.Repeat("b", 80000),
			"extra": strings.Repeat("c", 80000),
		},
		Authors: map[string]Author{"big": agentBy, "other": agentBy, "extra": agentBy},
	}
	deletedStillOver, err := stillOver.Change("big", nil, agentBy, false)
	if err != nil || len(deletedStillOver.Notes) != 2 || deletedStillOver.UsedBytes() <= ProjectMemoryLimit {
		t.Fatalf("over-limit delete leaving over-limit scope failed: %+v (%v)", deletedStillOver, err)
	}
	// Consolidate that retires enough bytes to land within the limit succeeds.
	merged, err := oversized.Consolidate("merged", strings.Repeat("c", 1000), []string{"big", "other"}, agentBy)
	if err != nil || len(merged.Notes) != 1 || merged.UsedBytes() != 1006 {
		t.Fatalf("over-limit consolidate to under-limit failed: %v", err)
	}
}

func TestMemoryTypedValidationErrors(t *testing.T) {
	m := Memory{Project: "/app"}
	body := "ok"
	if _, err := m.Change("bad\nname", &body, Author{}, false); !errors.Is(err, ErrInvalidNoteName) {
		t.Fatalf("got %v, want ErrInvalidNoteName", err)
	}
	blank := "   "
	if _, err := m.Change("good", &blank, Author{}, false); !errors.Is(err, ErrInvalidNoteBody) {
		t.Fatalf("got %v, want ErrInvalidNoteBody", err)
	}
	if _, err := m.Consolidate("good", "ok", []string{"good"}, Author{Provider: "codex"}); !errors.Is(err, ErrInvalidNoteName) {
		t.Fatalf("got %v, want ErrInvalidNoteName", err)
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

func TestConsolidateAndUndo(t *testing.T) {
	now := time.Unix(10, 0).UTC()
	autoBy := Author{FromPrompt: true, Provider: "codex", Thread: "t1", Run: "r1", At: now}
	agentBy := Author{Provider: "claude", Thread: "t1", Run: "r2", At: now}
	userBy := Author{At: now}
	if (Author{}).Automated() || userBy.Automated() ||
		!(Author{FromPrompt: true}).Automated() || !(Author{Provider: "codex"}).Automated() ||
		!(Author{Thread: "t1"}).Automated() || !(Author{Run: "r1"}).Automated() {
		t.Fatal("unexpected Automated classification")
	}

	m := Memory{
		Project:  "/app",
		Revision: 4,
		Notes: map[string]string{
			"preference-a": "include line numbers",
			"review-old":   "check errors",
			"manual":       "never touch prod",
			"legacy":       "older manual note",
		},
		Authors: map[string]Author{
			"preference-a": autoBy,
			"review-old":   agentBy,
			"manual":       userBy,
		},
	}

	// Empty replaces delegates to Change.
	single, err := m.Consolidate("new-note", "body", nil, agentBy)
	if err != nil || single.Revision != 5 || single.Notes["new-note"] != "body" || len(single.Previous.Removed) != 0 {
		t.Fatal(single, err)
	}

	// Consolidate into a brand-new topic note while retiring two automated notes.
	merged, err := m.Consolidate("review-rules", "check errors and include line numbers", []string{"preference-a", "review-old"}, agentBy)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Revision != 5 || len(merged.Notes) != 3 || merged.Notes["review-rules"] != "check errors and include line numbers" ||
		merged.Notes["manual"] != "never touch prod" || merged.Notes["legacy"] != "older manual note" ||
		merged.Authors["review-rules"] != agentBy || len(merged.Previous.Removed) != 2 {
		t.Fatal(merged)
	}
	if _, exists := merged.Notes["preference-a"]; exists {
		t.Fatal("replaced auto note still present")
	}
	if _, exists := merged.Authors["review-old"]; exists {
		t.Fatal("replaced agent author still present")
	}
	// Original memory and clone isolation remain intact.
	if len(m.Notes) != 4 || m.Revision != 4 {
		t.Fatal("original mutated", m)
	}
	cloned := merged.Clone()
	cloned.Previous.Removed[0].Name = "tampered"
	if merged.Previous.Removed[0].Name != "preference-a" {
		t.Fatal("Previous.Removed aliased across Clone")
	}
	// Select never exposes Previous or Previous.Removed.
	selected, err := merged.Select("", "")
	if err != nil || selected.Previous.Name != "" || len(selected.Previous.Removed) != 0 {
		t.Fatal(selected, err)
	}
	// Undo removes the newly created note and restores every retired note with its original author.
	undone, err := merged.Change("", nil, Author{}, true)
	if err != nil || undone.Revision != 6 || !maps.Equal(undone.Notes, m.Notes) || !maps.Equal(undone.Authors, m.Authors) {
		t.Fatal(undone, err)
	}
	if _, err := undone.Change("", nil, Author{}, true); err == nil {
		t.Fatal("second undo must fail")
	}

	// Consolidate updating an existing note and retiring another automated note.
	updated, err := m.Consolidate("review-old", "check errors and include line numbers", []string{"preference-a"}, agentBy)
	if err != nil || updated.Revision != 5 || len(updated.Notes) != 3 || updated.Notes["review-old"] != "check errors and include line numbers" {
		t.Fatal(updated, err)
	}
	undoneUpdate, err := updated.Change("", nil, Author{}, true)
	if err != nil || undoneUpdate.Revision != 6 || !maps.Equal(undoneUpdate.Notes, m.Notes) || !maps.Equal(undoneUpdate.Authors, m.Authors) {
		t.Fatal(undoneUpdate, err)
	}

	// Consolidate frees space before checking size and entry limits.
	nearFull := Memory{
		Project: "/app",
		Notes:   map[string]string{"a": strings.Repeat("x", ProjectMemoryLimit/2-1), "b": strings.Repeat("y", ProjectMemoryLimit/2-1)},
		Authors: map[string]Author{"a": autoBy, "b": agentBy},
	}
	shrunk, err := nearFull.Consolidate("merged", strings.Repeat("z", ProjectMemoryLimit-len("merged")), []string{"a", "b"}, agentBy)
	if err != nil || len(shrunk.Notes) != 1 || shrunk.Notes["merged"] != strings.Repeat("z", ProjectMemoryLimit-len("merged")) {
		t.Fatal(shrunk, err)
	}
	if _, err := nearFull.Consolidate("merged", strings.Repeat("z", ProjectMemoryLimit-len("merged")+1), []string{"a", "b"}, agentBy); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("expected ErrMemoryFull, got %v", err)
	}
	// Consolidation clears Author entry when zero Author is passed.
	zeroAuth, err := nearFull.Consolidate("merged", "small", []string{"a"}, Author{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := zeroAuth.Authors["merged"]; ok {
		t.Fatal("expected zero author to be omitted")
	}
}

func TestConsolidateRejectsProtectedAndInvalidInputs(t *testing.T) {
	now := time.Unix(10, 0).UTC()
	autoBy := Author{FromPrompt: true, Provider: "codex", At: now}
	agentBy := Author{Provider: "claude", Thread: "t1", Run: "r1", At: now}
	userBy := Author{At: now}
	m := Memory{
		Project:  "/app",
		Revision: 2,
		Notes: map[string]string{
			"auto":     "from prompt",
			"manual":   "user note",
			"imported": "imported note",
			"legacy":   "legacy note",
		},
		Authors: map[string]Author{
			"auto":     autoBy,
			"manual":   userBy,
			"imported": userBy,
		},
	}

	// Manual, imported, and legacy notes cannot be overwritten, deleted, targeted
	// as a consolidation destination, or retired via replaces by automated writers.
	for _, protected := range []string{"manual", "imported", "legacy"} {
		body := "hijacked"
		for _, by := range []Author{autoBy, agentBy} {
			if _, err := m.Change(protected, &body, by, false); !errors.Is(err, ErrProtectedNote) {
				t.Fatalf("Change overwrite %s: got %v, want ErrProtectedNote", protected, err)
			}
			if _, err := m.Change(protected, nil, by, false); !errors.Is(err, ErrProtectedNote) {
				t.Fatalf("Change delete %s: got %v, want ErrProtectedNote", protected, err)
			}
			if _, err := m.Consolidate(protected, body, nil, by); !errors.Is(err, ErrProtectedNote) {
				t.Fatalf("Consolidate direct %s: got %v, want ErrProtectedNote", protected, err)
			}
			if _, err := m.Consolidate(protected, body, []string{"auto"}, by); !errors.Is(err, ErrProtectedNote) {
				t.Fatalf("Consolidate target %s: got %v, want ErrProtectedNote", protected, err)
			}
			if _, err := m.Consolidate("topic", body, []string{protected}, by); !errors.Is(err, ErrProtectedNote) {
				t.Fatalf("Consolidate replaces %s: got %v, want ErrProtectedNote", protected, err)
			}
		}
	}
	// Explicit user edits can still overwrite and delete manual/imported/legacy notes.
	editedBody := "user edited"
	for _, key := range []string{"manual", "imported", "legacy"} {
		updated, err := m.Change(key, &editedBody, userBy, false)
		if err != nil || updated.Notes[key] != editedBody {
			t.Fatalf("user edit %s failed: %v", key, err)
		}
		deleted, err := updated.Change(key, nil, userBy, false)
		if err != nil {
			t.Fatalf("user delete %s failed: %v", key, err)
		}
		if _, exists := deleted.Notes[key]; exists {
			t.Fatalf("user delete %s kept note", key)
		}
	}
	// A previously automated note edited by a user becomes protected from automated overwrite and removal,
	// while undoing that user edit restores the original automated note and author.
	edited, err := m.Change("auto", &editedBody, userBy, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edited.Change("auto", &editedBody, agentBy, false); !errors.Is(err, ErrProtectedNote) {
		t.Fatalf("user-edited note should be protected from overwrite: %v", err)
	}
	if _, err := edited.Consolidate("topic", "body", []string{"auto"}, autoBy); !errors.Is(err, ErrProtectedNote) {
		t.Fatalf("user-edited note should be protected from replace: %v", err)
	}
	undoneUserEdit, err := edited.Change("", nil, Author{}, true)
	if err != nil || undoneUserEdit.Notes["auto"] != "from prompt" || undoneUserEdit.Authors["auto"] != autoBy {
		t.Fatalf("undoing user edit over automated note failed: %+v (%v)", undoneUserEdit, err)
	}
	clearedAuthor, err := m.Change("auto", &editedBody, Author{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := clearedAuthor.Authors["auto"]; exists {
		t.Fatalf("overwriting authored note with zero author kept stale author: %+v", clearedAuthor.Authors)
	}
	// Missing replaced note returns ErrNoteMissing.
	if _, err := m.Consolidate("topic", "body", []string{"missing"}, autoBy); !errors.Is(err, ErrNoteMissing) {
		t.Fatalf("missing: got %v, want ErrNoteMissing", err)
	}
	// Invalid names, bodies, duplicates, and self-replacement fail without mutation.
	for _, tc := range []struct {
		name, body string
		replaces   []string
		want       error
	}{
		{"", "body", []string{"auto"}, ErrInvalidNoteName},
		{strings.Repeat("k", 129), "body", []string{"auto"}, ErrInvalidNoteName},
		{"bad\nkey", "body", []string{"auto"}, ErrInvalidNoteName},
		{"\xff", "body", []string{"auto"}, ErrInvalidNoteName},
		{"topic", "   ", []string{"auto"}, ErrInvalidNoteBody},
		{"topic", "\xff", []string{"auto"}, ErrInvalidNoteBody},
		{"auto", "body", []string{"auto"}, ErrInvalidNoteName},
		{"topic", "body", []string{"auto", "auto"}, ErrInvalidNoteName},
		{"topic", "body", []string{""}, ErrInvalidNoteName},
		{"topic", "body", []string{"bad\nkey"}, ErrInvalidNoteName},
	} {
		if _, err := m.Consolidate(tc.name, tc.body, tc.replaces, autoBy); !errors.Is(err, tc.want) {
			t.Fatalf("for %+v: got %v, want %v", tc, err, tc.want)
		}
	}
	// Undoing a consolidation that created a new note still enforces total byte limits.
	over := Memory{
		Project: GlobalMemory,
		Notes:   map[string]string{"topic": "ok", "pad": strings.Repeat("a", 8180)},
		Previous: PreviousNote{
			Name:    "topic",
			Removed: []PreviousNote{{Name: "old", Value: strings.Repeat("b", 100), By: autoBy}},
		},
	}
	if _, err := over.Change("", nil, userBy, true); !errors.Is(err, ErrMemoryFull) {
		t.Fatalf("expected undo exceeding byte limit to fail with ErrMemoryFull, got %v", err)
	}
}
