package lineinput

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestPollLeavesIncompleteKeysForNextRead(t *testing.T) {
	var input bytes.Buffer
	d := newDecoder(&input)
	ready := func() bool { return input.Len() > 0 }
	for _, s := range []struct {
		s string
		k Key
	}{
		{"\xe6", Key{}}, {"\x97", Key{}}, {"\xa5", Key{Kind: KeyRune, Rune: '日'}},
		{"\033", Key{}}, {"[", Key{}}, {"A", Key{Kind: KeyUp}},
		{"\033O", Key{}}, {"D", Key{Kind: KeyLeft}},
		{"\033[20", Key{}}, {"0~", Key{Kind: KeyPasteStart}},
		{"\033", Key{}}, {"", Key{}}, {"[201~", Key{Kind: KeyPasteEnd}},
		{"\033", Key{}}, {"", Key{Kind: KeyEscape}},
		{"\033\003", Key{Kind: KeyEscape}}, {"", Key{Kind: KeyCtrlC}},
		{"", Key{}},
	} {
		input.WriteString(s.s)
		k, ok, err := d.Poll(ready)
		if err != nil || k != s.k || ok != (s.k.Kind != KeyNone) {
			t.Fatalf("%q: got %v/%v/%v, want %v", s.s, k, ok, err, s.k)
		}
	}
	if _, ok, err := d.Poll(func() bool { return true }); ok || !errors.Is(err, io.EOF) {
		t.Fatal(ok, err)
	}
}

func TestPendingSurvivesTurnBoundaries(t *testing.T) {
	for _, verb := range []string{"requeue", "discard", "done", "interrupt", "failure", "split paste"} {
		t.Run(verb, func(t *testing.T) {
			var out, input bytes.Buffer
			e := &Editor{Reader: New(&input, &out), Out: &out, Raw: func() (func(), error) { return func() {}, nil }, ANSI: true, Chrome: true}
			p := e.BeginPending("running › ", "type here")
			p.Draw(&out, 60, "status")
			if k := p.st.cursorRow; k != 1 {
				t.Fatal(k)
			}
			start := "one\ntwo\nthree\nfour"
			p.Press(Key{Kind: KeyPasteStart})
			if p.Recall("ignored") {
				t.Fatal("recalled during a paste")
			}
			for _, r := range start {
				if r == '\n' {
					p.Press(Key{Kind: KeyEnter})
				} else {
					p.Press(Key{Kind: KeyRune, Rune: r})
				}
			}
			if _, stop := p.Press(Key{Kind: KeyCtrlC}); stop {
				t.Fatal("paste interrupted")
			}
			if verb == "split paste" {
				p.Clear(&out, 60)
				input.WriteString("\033[201~\r")
				if got, err := e.Edit(t.Context(), "> "); got != start || err != nil {
					t.Fatal(got, err)
				}
				return
			}
			p.Press(Key{Kind: KeyPasteEnd})
			for _, r := range " 日本" {
				p.Press(Key{Kind: KeyRune, Rune: r})
			}
			p.Press(Key{Kind: KeyLeft})
			p.Draw(&out, 60, "status")
			p.Draw(&out, 12, "narrow")
			if p.st.cursorRow <= 1 || !strings.Contains(out.String(), "[Pasted #1: 4 lines]") {
				t.Fatalf("reflow %q", out.String())
			}
			want := start + " 日語本"
			initial := ""
			switch verb {
			case "requeue", "discard", "done":
				if !p.Recall("queued") || p.Recall("again") || !p.Recalling() {
					t.Fatal("recall state")
				}
				p.Press(Key{Kind: KeyRune, Rune: '!'})
				switch verb {
				case "requeue":
					if got, stop := p.Press(Key{Kind: KeyEnter}); got != "queued!" || stop || p.Recalling() {
						t.Fatal(got, stop)
					}
				case "discard":
					p.Press(Key{Kind: KeyEscape})
				case "done":
					p.Clear(&out, 12)
					input.WriteString("\r")
					if got, err := e.Edit(t.Context(), "> "); got != "queued!" || err != nil {
						t.Fatal(got, err)
					}
					p = e.BeginPending("running › ", "")
				}
			case "interrupt":
				if got, stop := p.Press(Key{Kind: KeyCtrlC}); !stop || got != "" {
					t.Fatal(got, stop)
				}
				p.Clear(&out, 12)
				p = e.BeginPending("running › ", "")
			case "failure":
				initial = "failed"
				want = initial + "\n" + start + " 日本語"
			}
			p.Draw(&out, 20, "")
			p.Clear(&out, 32)
			input.WriteString("語\r")
			if got, err := e.EditWithInitial(t.Context(), "> ", initial); got != want || err != nil {
				t.Fatalf("got %q/%v want %q", got, err, want)
			}
		})
	}
}

func TestCardLeavesTheDraftAlone(t *testing.T) {
	var out bytes.Buffer
	e := &Editor{Out: &out, ANSI: true, Chrome: true}
	p := e.BeginPending("> ", "type here")
	p.Press(Key{Kind: KeyRune, Rune: 'x'})
	card := e.BeginCard()
	card.SetTitle("", "title")
	p.Draw(&out, 40, "status")
	p.Clear(&out, 40)
	out.Reset()
	card.Draw(&out, 40, "body")
	if got := out.String(); !strings.Contains(got, "title") || !strings.Contains(got, "body") || strings.Contains(got, "type here") || strings.Contains(got, "> x") {
		t.Fatalf("%q", got)
	}
	card.Clear(&out, 40)
	out.Reset()
	p.Draw(&out, 40, "status")
	if got := out.String(); !strings.Contains(got, "> x") || strings.Contains(got, "title") || !p.Typing() {
		t.Fatalf("%q", got)
	}
}

func TestCardTitleReflowsWideCharacters(t *testing.T) {
	var out bytes.Buffer
	card := (&Editor{Out: &out, ANSI: true, Chrome: true}).BeginCard()
	card.SetTitle("\033[1m? btw \033[0m", strings.Repeat("川", 12)) // 30 cells
	card.Draw(&out, 40, "body")
	// The rule takes three rows of 15 cells and the title as many, since a
	// wide character does not fit in the last cell of a row.
	if card.Reflow(15); card.st.cursorRow != 5 {
		t.Fatal(card.st.cursorRow)
	}
}
