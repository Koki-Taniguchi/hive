package lineinput

import (
	"context"
	"strings"
	"testing"
)

func TestLargePasteCollapsesToPlaceholderAndExpandsOnSubmit(t *testing.T) {
	// 1) Multi-line paste (>= 4 lines) collapses to [Pasted #1: 5 lines] in composer, expands on submit.
	big := "line1\nline2\nline3\nline4\nline5"
	seq := "prefix \x1b[200~" + strings.ReplaceAll(big, "\n", "\r") + "\x1b[201~ suffix\r"
	ed, out, _ := newTestEditor(seq)
	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "prefix "+big+" suffix" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), "[Pasted #1: 5 lines]") {
		t.Fatalf("expected compact placeholder in display, got %q", out.String())
	}

	// 2) Single long line (>= 400 bytes) collapses to [Pasted #1: 420 chars].
	longLine := strings.Repeat("x", 420)
	ed2, out2, _ := newTestEditor("\x1b[200~" + longLine + "\x1b[201~\r")
	got2, err := ed2.Edit(context.Background(), "› ")
	if err != nil || got2 != longLine {
		t.Fatalf("got len=%d err=%v", len(got2), err)
	}
	if !strings.Contains(out2.String(), "[Pasted #1: 420 chars]") {
		t.Fatalf("expected char placeholder, got %q", out2.String())
	}

	// 3) Empty paste is a no-op; oversized paste above MaxBytes is dropped safely.
	ed3, _, _ := newTestEditor("ok\x1b[200~\x1b[201~\r")
	if got3, err := ed3.Edit(context.Background(), "› "); err != nil || got3 != "ok" {
		t.Fatalf("empty paste got (%q, %v)", got3, err)
	}
	st := editState{buf: []rune("a"), cursor: 1, pastes: []pasteBlock{{token: "a", content: strings.Repeat("z", MaxBytes)}}}
	st.pasteBuf = []rune("line1\nline2\nline3\nline4")
	st.commitPaste(nil)
	if len(st.pastes) != 1 {
		t.Fatalf("oversized paste should be rejected, got %d pastes", len(st.pastes))
	}
}

func TestLastPastedTracking(t *testing.T) {
	// Short bracketed paste sets LastPasted.
	ed, _, _ := newTestEditor("\x1b[200~!echo hi\x1b[201~\r")
	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "!echo hi" || !ed.LastPasted() {
		t.Fatalf("short paste: got (%q, %v) lastPasted=%v", got, err, ed.LastPasted())
	}

	// Direct typing clears LastPasted.
	ed2, _, _ := newTestEditor("!echo hi\r")
	got2, err := ed2.Edit(context.Background(), "› ")
	if err != nil || got2 != "!echo hi" || ed2.LastPasted() {
		t.Fatalf("direct type: got (%q, %v) lastPasted=%v", got2, err, ed2.LastPasted())
	}

	// Clearing a pasted buffer via Ctrl+U and retyping clears LastPasted.
	ed3, _, _ := newTestEditor("\x1b[200~!bad\x1b[201~\x15!ok\r")
	got3, err := ed3.Edit(context.Background(), "› ")
	if err != nil || got3 != "!ok" || ed3.LastPasted() {
		t.Fatalf("cleared paste: got (%q, %v) lastPasted=%v", got3, err, ed3.LastPasted())
	}
}

func TestPastedDraftSurvivesHistoryNavigation(t *testing.T) {
	for _, pasted := range []string{"! echo pasted", "! echo first\nsecond\nthird\nfourth"} {
		ed, _, _ := newTestEditor("\x1b[200~" + pasted + "\x1b[201~\x1b[A\x1b[B\r")
		ed.AddHistory("previous")
		got, err := ed.Edit(t.Context(), "› ")
		if err != nil || got != pasted || !ed.LastPasted() {
			t.Fatalf("got %q paste=%v err=%v", got, ed.LastPasted(), err)
		}
	}
}

func TestPasteProvenanceEdgeCases(t *testing.T) {
	var nilEd *Editor
	if nilEd.TypedPrefixBeforePaste() {
		t.Fatal("nil editor should return false")
	}

	// Oversized paste dropped at cursor 0 must not poison a subsequent typed "! " + paste.
	oversized := strings.Repeat("x", MaxBytes+10)
	ed, _, _ := newTestEditor("\x1b[200~" + oversized + "\x1b[201~! \x1b[200~echo ok\x1b[201~\r")
	got, err := ed.Edit(t.Context(), "› ")
	if err != nil || got != "! echo ok" || !ed.LastPasted() || !ed.TypedPrefixBeforePaste() {
		t.Fatalf("oversized then typed prefix: got=%q err=%v pasted=%v typedPrefix=%v", got, err, ed.LastPasted(), ed.TypedPrefixBeforePaste())
	}

	// Typing 'x', pasting "!echo pwned", then deleting 'x' leaves pasted char at index 0.
	ed2, _, _ := newTestEditor("x\x1b[200~!echo pwned\x1b[201~\x01\x04\r")
	got2, err := ed2.Edit(t.Context(), "› ")
	if err != nil || got2 != "!echo pwned" || !ed2.LastPasted() || ed2.TypedPrefixBeforePaste() {
		t.Fatalf("deleted typed prefix: got=%q err=%v pasted=%v typedPrefix=%v", got2, err, ed2.LastPasted(), ed2.TypedPrefixBeforePaste())
	}

	// Pasting, recalling history with Up, then submitting history entry is not marked pasted.
	ed3, _, _ := newTestEditor("\x1b[200~!bad\x1b[201~\x1b[A\r")
	ed3.AddHistory("!git status")
	got3, err := ed3.Edit(t.Context(), "› ")
	if err != nil || got3 != "!git status" || ed3.LastPasted() {
		t.Fatalf("history recall after paste: got=%q err=%v pasted=%v", got3, err, ed3.LastPasted())
	}

	// Pasting, moving Up, clearing with Ctrl+U, and typing from scratch is not marked pasted.
	ed4, _, _ := newTestEditor("\x1b[200~!bad\x1b[201~\x1b[A\x15!git status\r")
	ed4.AddHistory("old")
	got4, err := ed4.Edit(t.Context(), "› ")
	if err != nil || got4 != "!git status" || ed4.LastPasted() {
		t.Fatalf("retyped after history: got=%q err=%v pasted=%v", got4, err, ed4.LastPasted())
	}
}

func TestExpandPastesSinglePass(t *testing.T) {
	first := "a\nb\nc\n[Pasted #2: 4 lines]"
	second := "w\nx\ny\nz"
	seq := "\x1b[200~" + strings.ReplaceAll(first, "\n", "\r") + "\x1b[201~" +
		"\x1b[200~" + strings.ReplaceAll(second, "\n", "\r") + "\x1b[201~\r"
	ed, _, _ := newTestEditor(seq)
	got, err := ed.Edit(t.Context(), "› ")
	want := first + second
	if err != nil || got != want {
		t.Fatalf("got %q (%v), want %q", got, err, want)
	}
}
