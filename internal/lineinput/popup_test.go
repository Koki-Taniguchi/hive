package lineinput

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
)

func TestPopupRefreshPreservesSelectionAndInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		ed, out, _ := newTestEditor("")
		ed.Reader = New(r, out)
		updates := make(chan struct{}, 1)
		ed.PopupChanged = updates
		choices := []PopupItem{{Label: "alpha", Insert: "alpha", Submit: true}, {Label: "beta", Insert: "beta", Submit: true}}
		ed.Popup = func(string) Popup { return Popup{Title: "Candidates", Items: choices, Start: 1} }
		done := make(chan result, 1)
		go func() {
			text, err := ed.Edit(t.Context(), "› ")
			done <- result{text, err}
		}()
		synctest.Wait()
		io.WriteString(w, "/\x1b[B")
		synctest.Wait()
		out.Reset()
		updates <- struct{}{}
		synctest.Wait()
		if out.Len() != 0 {
			t.Fatal("repainted identical candidates", out.String())
		}
		choices = append([]PopupItem{{Label: "extra", Insert: "extra"}}, choices...)
		updates <- struct{}{}
		synctest.Wait()
		if !strings.Contains(out.String(), "▸ beta") {
			t.Fatal(out.String())
		}
		close(updates)
		synctest.Wait()
		io.WriteString(w, "\r")
		if got := <-done; got.text != "/beta" || got.err != nil {
			t.Fatal(got)
		}
	})
}

func TestEditorInlinePopupNavigationAndAccept(t *testing.T) {
	popup := func(prefix string) Popup {
		if !strings.HasPrefix(prefix, "/") {
			return Popup{}
		}
		all := []PopupItem{
			{Label: "/alpha", Description: "first", Insert: "/alpha", Submit: true},
			{Label: "/beta", Description: "second", Insert: "/beta ", Submit: false},
			{Label: "/gamma", Description: "third", Insert: "/gamma", Submit: true},
			{Label: "/delta", Description: "fourth", Insert: "/delta", Submit: true},
			{Label: "/epsilon", Description: "fifth", Insert: "/epsilon", Submit: true},
			{Label: "/zeta", Description: "sixth", Insert: "/zeta", Submit: true},
			{Label: "/eta", Description: "seventh", Insert: "/eta", Submit: true},
		}
		var out []PopupItem
		for _, item := range all {
			if strings.HasPrefix(item.Label, prefix) {
				out = append(out, item)
			}
		}
		return Popup{Title: "Commands", Start: 0, Items: out}
	}

	// Type "/", navigate down 6 times (scrolls window), up once, Enter -> submits "/zeta".
	ed, out, _ := newTestEditor("/" + strings.Repeat("\x1b[B", 6) + "\x1b[A\r")
	ed.Popup = popup
	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "/zeta" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), "Commands") || !strings.Contains(out.String(), "▸ /zeta") {
		t.Fatalf("missing popup rendering: %q", out.String())
	}

	// Non-submitting item (/beta) inserts trailing space and stays in editor; Esc dismisses popup.
	ed2, _, _ := newTestEditor("/b\t" + "arg\r")
	ed2.Popup = popup
	got2, err := ed2.Edit(context.Background(), "› ")
	if err != nil || got2 != "/beta arg" {
		t.Fatalf("got (%q, %v)", got2, err)
	}

	// Non-submitting Enter keeps editing; Esc closes popup so Enter submits raw text.
	ed3, _, _ := newTestEditor("/b\r" + "world\r")
	ed3.Popup = popup
	got3, err := ed3.Edit(context.Background(), "› ")
	if err != nil || got3 != "/beta world" {
		t.Fatalf("got (%q, %v)", got3, err)
	}

	ed4, _, _ := newTestEditor("/a\x1bx\r")
	ed4.Popup = popup
	got4, err := ed4.Edit(context.Background(), "› ")
	if err != nil || got4 != "/a" {
		t.Fatalf("dismissed popup got (%q, %v)", got4, err)
	}

	// Non-ANSI popup rendering (both with and without descriptions).
	ed5, out5, _ := newTestEditor("/\r")
	ed5.ANSI = false
	ed5.Popup = func(prefix string) Popup {
		if prefix == "/" {
			return Popup{Title: "Plain", Start: 0, Items: []PopupItem{{Label: "/x", Insert: "/x", Submit: true}}}
		}
		return Popup{}
	}
	got5, err := ed5.Edit(context.Background(), "› ")
	if err != nil || got5 != "/x" || !strings.Contains(out5.String(), "▸ /x") {
		t.Fatalf("plain popup got (%q, %v, %q)", got5, err, out5.String())
	}
}

func TestEditorCtrlRHistorySearchPopup(t *testing.T) {
	// Open Ctrl+R, type "zzz" (empty match), Ctrl+U, type "auth", backspace, Ctrl+R/Up/Down, Enter -> edits then submits.
	seq := "\x12" + "zzz" + "\x15" + "auth" + "\x7f" + "\x12" + "\x1b[B" + "\r" + " now\r"
	ed, out, _ := newTestEditor(seq)
	ed.AddHistory("fix auth bug")
	ed.AddHistory("refactor parser")
	ed.AddHistory("review auth middleware")

	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "review auth middleware now" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), "History search") || !strings.Contains(out.String(), "No matching items") {
		t.Fatalf("missing history search UI: %q", out.String())
	}

	// A pasted line is searched for, but its end neither accepts nor submits.
	edPaste, _, _ := newTestEditor("\x12\x1b[200~auth\r\rmore\r\x1b[201~\r now\r")
	edPaste.history = ed.history
	if got, err := edPaste.Edit(context.Background(), "› "); err != nil || got != "review auth middleware now" {
		t.Fatalf("pasted search: got %q/%v", got, err)
	}

	// Escape cancels Ctrl+R without modifying buffer.
	ed2, _, _ := newTestEditor("keep\x12fix\x1bx\r")
	ed2.AddHistory("fix auth bug")
	got2, err := ed2.Edit(context.Background(), "› ")
	if err != nil || got2 != "keep" {
		t.Fatalf("got (%q, %v)", got2, err)
	}

	// Non-ANSI empty history search.
	ed3, out3, _ := newTestEditor("\x12\x1bx\r")
	ed3.ANSI = false
	if _, err := ed3.Edit(context.Background(), "› "); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out3.String(), "No matching items") {
		t.Fatalf("missing plain empty notice: %q", out3.String())
	}
}

func TestRenderPopupSanitizesControlCharacters(t *testing.T) {
	ed, out, _ := newTestEditor("/\x03")
	ed.Popup = func(prefix string) Popup {
		if prefix != "/" {
			return Popup{}
		}
		return Popup{
			Title: "Files\x1b[2J",
			Start: 0,
			Items: []PopupItem{
				{Label: "audit\x1b[2J\u202e.txt", Description: "dir\x1b]0;pwn\x07\u009b", Insert: "audit.txt"},
			},
		}
	}
	if _, err := ed.Edit(t.Context(), "› "); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, bad := range []string{"\x1b[2J", "\x1b]0;", "\x07", "\u009b", "\u202e"} {
		if strings.Contains(got, bad) {
			t.Fatalf("popup render leaked control sequence %q in %q", bad, got)
		}
	}
}
