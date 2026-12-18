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
	st.commitPaste()
	if len(st.pastes) != 1 {
		t.Fatalf("oversized paste should be rejected, got %d pastes", len(st.pastes))
	}
}
