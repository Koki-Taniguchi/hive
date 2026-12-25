package lineinput

import (
	"fmt"
	"strings"
	"testing"
)

func shellEditor(input string) (*Editor, *strings.Builder) {
	ed, _, _ := newTestEditor(input)
	var out strings.Builder
	ed.Out, ed.Chrome, ed.ShellPrompt = &out, true, "\033[1;35m! \033[0m"
	ed.Footer = func(int) string { return fmt.Sprintf("shell=%t", ed.TypingShell()) }
	return ed, &out
}

func TestShellModeKeys(t *testing.T) {
	const left, home, clearLine, clearWord, back = "\033[D", "\001", "\025", "\027", "\x7f"
	for _, tc := range []struct{ name, keys, want string }{
		{"typed", "!ls -l", "!ls -l"},
		{"insert at the start of the command", "!ls" + home + "sudo ", "!sudo ls"},
		{"left stops at the prompt", "!l" + left + left + left + "a", "!al"},
		{"word stays in the mode", "!ls" + clearWord + "pwd", "!pwd"},
		{"line stays in the mode", "!ls -l" + clearLine + "pwd", "!pwd"},
		{"backspace leaves an empty command", "!" + back + "hi", "hi"},
		{"backspace leaves with the text", "!ls" + home + back, "ls"},
		{"second ctrl+u leaves", "!ls" + clearLine + clearLine + "hi", "hi"},
		{"later mark is text", "hi!" + home + "x", "xhi!"},
		{"mark before a text starts a command", "ls" + home + "!", "!ls"},
		{"second line", "!a\\\rb" + home + "c", "!a\ncb"},
	} {
		ed, _ := shellEditor(tc.keys + "\r")
		if got, err := ed.Edit(t.Context(), "> "); got != tc.want || err != nil {
			t.Errorf("%s: got %q/%v, want %q", tc.name, got, err, tc.want)
		}
	}
	ed, _ := shellEditor("")
	st := &editState{shellPrompt: "! ", buf: []rune("!"), cursor: 1}
	if ed.applyKey(st, Key{Kind: KeyEscape}) != editRedraw || len(st.buf) != 0 {
		t.Errorf("esc kept %q", string(st.buf))
	}
	st = &editState{shellPrompt: "! ", buf: []rune("!ls"), cursor: 3}
	if ed.applyKey(st, Key{Kind: KeyEscape}) != editNone || string(st.buf) != "!ls" {
		t.Errorf("esc dropped a command: %q", string(st.buf))
	}
}

func TestDraftOfARunningTurnBecomesACommand(t *testing.T) {
	ed, _ := shellEditor("sudo \r")
	p := ed.BeginPending("> ", "")
	for _, r := range "!ls" {
		p.Press(Key{Kind: KeyRune, Rune: r})
	}
	p.Press(Key{Kind: KeyHome})
	if got, err := ed.Edit(t.Context(), "> "); got != "!sudo ls" || err != nil {
		t.Fatal(got, err)
	}
}

func TestShellModeDisplay(t *testing.T) {
	ed, out := shellEditor("!\r")
	if _, err := ed.Edit(t.Context(), "> "); err != nil {
		t.Fatal(err)
	}
	before, after, _ := strings.Cut(out.String(), "shell=true")
	if !strings.Contains(before, "> ") || strings.Contains(before, "\033[35m─") || strings.Contains(after, "> ") || !strings.Contains(after, "\033[35m─") || !strings.Contains(after, "\033[1;35m! \033[0m") {
		t.Fatalf("frames %q / %q", before, after)
	}

	s := editState{prompt: "> ", shellPrompt: "! ", width: 8, buf: []rune("!日本語xy\nz")}
	for cursor, want := range []string{0: "0,2", 1: "0,2", 2: "0,4", 3: "0,6", 4: "1,0", 5: "1,1", 6: "1,2", 7: "2,2", 8: "2,3"} {
		s.cursor = cursor
		var b strings.Builder
		s.renderFrame(&b, false)
		if row, col, _ := s.inputLayout(8); fmt.Sprintf("%d,%d", row, col) != want || !strings.Contains(b.String(), "! 日本語xy\r\n") {
			t.Errorf("cursor %d at %d,%d, want %s: %q", cursor, row, col, want, b.String())
		}
	}
	s.width = 2
	var b strings.Builder
	s.renderFrame(&b, false)
	if s.promptWidth != 1 || !strings.Contains(b.String(), "!日") {
		t.Errorf("narrow prompt %q", b.String())
	}

	// While a turn runs, "!" starts no command.
	p := ed.BeginPending("> ", "")
	p.st.setText("!ls")
	b.Reset()
	p.Draw(&b, 40, "")
	if !strings.Contains(b.String(), "> !ls") {
		t.Errorf("busy input %q", b.String())
	}
}
