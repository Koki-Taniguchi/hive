package lineinput

import (
	"strings"
	"testing"
)

func TestPendingHeaderKeepsTheCursorInTheInput(t *testing.T) {
	e := &Editor{ANSI: true, Chrome: true}
	p := e.BeginPending("> ", "")
	p.Press(Key{Kind: KeyRune, Rune: 'x'})
	var out strings.Builder
	for _, tc := range []struct {
		width     int
		header    string
		cursorRow int
	}{{20, "", 1}, {20, "partial reply", 2}, {20, "partial reply more", 2}, {20, "", 1}} {
		out.Reset()
		p.DrawUnder(&out, tc.width, tc.header, "status")
		if p.st.cursorRow != tc.cursorRow || tc.header != "" && !strings.Contains(out.String(), tc.header) {
			t.Fatalf("%+v: row %d in %q", tc, p.st.cursorRow, out.String())
		}
	}
	// The terminal wraps the old header and rule before the next draw.
	p.DrawUnder(&out, 20, "partial reply more", "")
	if p.Reflow(10); p.st.cursorRow != 4 {
		t.Fatal(p.st.cursorRow)
	}
	// A wide character does not fit into the last cell of an odd width.
	p.DrawUnder(&out, 20, "\033[2m"+strings.Repeat("語", 10)+"\033[0m", "")
	if p.Reflow(5); p.st.cursorRow != 9 {
		t.Fatal(p.st.cursorRow)
	}
	p.Recall("queued")
	if p.st.header == "" {
		t.Fatal("recall lost the drawn header")
	}
}

// The layout counts a tab as one cell, so the terminal must not expand it.
func TestTabsTakeOneCell(t *testing.T) {
	var out strings.Builder
	p := (&Editor{Out: &out, ANSI: true}).BeginPending("> ", "")
	p.Recall("a\tb")
	p.Draw(&out, 20, "")
	if got := out.String(); strings.Contains(got, "\t") || !strings.Contains(got, "> a b") {
		t.Fatalf("%q", got)
	}
	if got, _ := p.Press(Key{Kind: KeyEnter}); got != "a\tb" {
		t.Fatalf("%q", got)
	}
}
