package lineinput

import (
	"strings"
	"testing"
)

const pasteOn, pasteOff = "\x1b[200~", "\x1b[201~"

func paste(text string) string { return pasteOn + text + pasteOff }

func existing(path string) bool { return !strings.Contains(path, "missing") }

func TestPastedImagesShowNumbersAndSubmitPaths(t *testing.T) {
	for name, tt := range map[string]struct{ keys, shown, want string }{
		"one":               {paste("/t/a.png") + " fix", "[#Image1] fix", "[#Image1:/t/a.png] fix"},
		"one by one":        {paste("/t/a.png") + paste("/t/b.JPG"), "[#Image1][#Image2]", "[#Image1:/t/a.png][#Image2:/t/b.JPG]"},
		"together":          {paste(`/t/a.png /t/my\ b.webp` + "\r"), "[#Image1][#Image2]", `[#Image1:/t/a.png][#Image2:/t/my\ b.webp]`},
		"in a sentence":     {"see " + paste("/t/a.jpeg") + "を", "see [#Image1]を", "see [#Image1:/t/a.jpeg]を"},
		"backspace":         {"x" + paste("/t/a.png") + "\x7f" + paste("/t/b.png"), "x[#Image1]", "x[#Image1:/t/b.png]"},
		"backspace text":    {paste("/t/a.png") + "ab\x7f", "[#Image1]a", "[#Image1:/t/a.png]a"},
		"typed number":      {"[#Image1] " + paste("/t/a.png"), "[#Image1] [#Image2]", "[#Image1] [#Image2:/t/a.png]"},
		"missing file":      {paste("/missing/a.png"), "/missing/a.png", "/missing/a.png"},
		"one missing":       {paste("/t/a.png /missing/b.png"), "/t/a.png /missing/b.png", "/t/a.png /missing/b.png"},
		"other file":        {paste("/t/a.txt"), "/t/a.txt", "/t/a.txt"},
		"text with a path":  {paste("see /t/a.png"), "see /t/a.png", "see /t/a.png"},
		"typed path":        {"/t/a.png", "/t/a.png", "/t/a.png"},
		"with a long paste": {paste("a\rb\rc\r[#Image1]") + paste("/t/a.png"), "[Pasted #1: 4 lines][#Image2]", "a\nb\nc\n[#Image1][#Image2:/t/a.png]"},
		"unescaped":         {paste("/t/a[1]$(pwd).png"), "[#Image1]", `[#Image1:/t/a\[1\]\$\(pwd\).png]`},
		"open escape":       {paste(`/t/a.png \`) + "x", `/t/a.png \x`, `/t/a.png \x`},
	} {
		t.Run(name, func(t *testing.T) {
			ed, _, _ := newTestEditor(tt.keys + "\r")
			ed.IsFile = existing
			shown := ""
			ed.Echo = func(text string) string { shown = text; return "" }
			if got, err := ed.Edit(t.Context(), "> "); err != nil || got != tt.want || shown != tt.shown {
				t.Fatalf("shown %q, submitted %q (%v)", shown, got, err)
			}
		})
	}

	ed, _, _ := newTestEditor(paste("/t/a.png") + "\r")
	if got, err := ed.Edit(t.Context(), "> "); err != nil || got != "/t/a.png" {
		t.Fatalf("without a file check: %q (%v)", got, err)
	}
}

func TestFileCheckGetsTheUnescapedPath(t *testing.T) {
	var checked string
	pastedImages(`/t/my\ \(1\)\].png`, func(path string) bool { checked = path; return true })
	if checked != "/t/my (1)].png" {
		t.Fatal(checked)
	}
}

func TestSubmittedImagesReturnAsNumbers(t *testing.T) {
	const a, b = "[#Image1:/t/a.png]", "[#Image1:/t/b.png]"
	for name, tt := range map[string]struct {
		history     string
		keys        string
		shown, want string
	}{
		"history":        {a + " x", "\x1b[A!", "[#Image1] x!", a + " x!"},
		"search":         {a + " x", "\x12x\r!", "[#Image1] x!", a + " x!"},
		"draft":          {"old", paste("/t/b.png") + "\x1b[A\x1b[B!", "[#Image1]!", b + "!"},
		"same number":    {a + "\n" + b + "\n" + b, "\x1b[A", "[#Image1]\n[#Image2]\n[#Image3]", a + "\n[#Image2:/t/b.png]\n[#Image3:/t/b.png]"},
		"reverse order":  {"[#Image2:/t/b.png]" + a, "\x1b[A", "[#Image2][#Image1]", "[#Image2:/t/b.png]" + a},
		"add to history": {a, "\x1b[A" + paste("/t/b.png"), "[#Image1][#Image2]", a + "[#Image2:/t/b.png]"},
		"unsafe label":   {"[#Image1:/t/$(pwd).png]", "\x1b[A", "[#Image1:/t/$(pwd).png]", "[#Image1:/t/$(pwd).png]"},
		"typed label":    {"old", a + "\x1b[A\x1b[B", a, a},
	} {
		t.Run(name, func(t *testing.T) {
			ed, _, _ := newTestEditor(tt.keys + "\r")
			ed.IsFile = existing
			ed.AddHistory(tt.history)
			shown := ""
			ed.Echo = func(text string) string { shown = text; return "" }
			if got, err := ed.Edit(t.Context(), "> "); err != nil || got != tt.want || shown != tt.shown {
				t.Fatalf("shown %q, submitted %q (%v)", shown, got, err)
			}
		})
	}
}

func TestImagesInAFollowUp(t *testing.T) {
	ed, out, _ := newTestEditor("")
	ed.IsFile = existing
	p := ed.BeginPending("> ", "")
	press := func(keys string) (message string) {
		d := newDecoder(strings.NewReader(keys))
		for {
			k, err := d.Next(t.Context())
			if err != nil {
				return message
			}
			message, _ = p.Press(k)
		}
	}
	// Both can be sent as one message.
	first, second := press(paste("/t/a.png")+"\r"), press(paste("/t/b.png")+"\r")
	if first != "[#Image1:/t/a.png]" || second != "[#Image2:/t/b.png]" {
		t.Fatal(first, second)
	}
	press(paste("/t/c.png"))
	if !p.Recall(first + "\n" + second) {
		t.Fatal("not recalled")
	}
	p.Draw(out, 60, "")
	if got := out.String(); !strings.Contains(got, "[#Image1]") || !strings.Contains(got, "[#Image2]") || strings.Contains(got, "/t/") {
		t.Fatalf("%q", got)
	}
	if got := press(paste("/t/d.png") + "\r"); got != "[#Image1:/t/a.png]\n[#Image2:/t/b.png][#Image4:/t/d.png]" {
		t.Fatal(got)
	}
	if got := press(paste("/t/e.png") + "\r"); got != "[#Image3:/t/c.png][#Image5:/t/e.png]" {
		t.Fatal(got)
	}
	ed.BeginPending("> ", "") // the numbers start again at the next prompt
	ed.Reader = New(strings.NewReader(paste("/t/f.png")+"\r"), out)
	if got, err := ed.Edit(t.Context(), "> "); err != nil || got != "[#Image1:/t/f.png]" {
		t.Fatal(got, err)
	}
}

func TestImageLabels(t *testing.T) {
	const text = `cp [#Image1:/t/a.png][#Image2:/t/my\ \[b\].png] "[#Image3]][#Image4"`
	if got := CollapseImages(text); got != `cp [#Image1][#Image2] "[#Image3]][#Image4"` {
		t.Fatal(got)
	}
	if got := ImagePaths(text); got != `cp /t/a.png /t/my\ \[b\].png "[#Image3]][#Image4"` {
		t.Fatal(got)
	}
}

func TestPlaceholderTokenAtomicMovementAndEdit(t *testing.T) {
	// Left from after [#Image1] jumps before it, so typing never splits the token.
	ed, _, _ := newTestEditor(paste("/t/a.png") + "\x1b[DX\x1b[CY\r")
	ed.IsFile = existing
	shown := ""
	ed.Echo = func(text string) string { shown = text; return "" }
	if got, err := ed.Edit(t.Context(), "> "); err != nil || got != "X[#Image1:/t/a.png]Y" || shown != "X[#Image1]Y" {
		t.Fatalf("image move/insert: shown %q, got %q (%v)", shown, got, err)
	}

	// Delete (and Ctrl+D) before [#Image1] removes the whole token.
	for _, del := range []string{"\x1b[3~", "\x04"} {
		ed2, _, _ := newTestEditor("a" + paste("/t/a.png") + "b\x1b[D\x1b[D" + del + "\r")
		ed2.IsFile = existing
		if got, err := ed2.Edit(t.Context(), "> "); err != nil || got != "ab" {
			t.Fatalf("delete %q: got %q (%v)", del, got, err)
		}
	}

	// Paste placeholder behaves as one unit for Left/Right, word motion, and Ctrl+W.
	big := "l1\nl2\nl3\nl4"
	ed3, _, _ := newTestEditor(paste(strings.ReplaceAll(big, "\n", "\r")) + "\x1b[DX\x1b[CY\r")
	if got, err := ed3.Edit(t.Context(), "> "); err != nil || got != "X"+big+"Y" {
		t.Fatalf("paste move/insert: got %q (%v)", got, err)
	}
	ed4, _, _ := newTestEditor("pre " + paste(strings.ReplaceAll(big, "\n", "\r")) + "\x17\r")
	if got, err := ed4.Edit(t.Context(), "> "); err != nil || got != "pre " {
		t.Fatalf("ctrl+w over paste: got %q (%v)", got, err)
	}
	ed5, _, _ := newTestEditor("pre " + paste(strings.ReplaceAll(big, "\n", "\r")) + "\x1bbX\x1bfY\r")
	if got, err := ed5.Edit(t.Context(), "> "); err != nil || got != "pre X"+big+"Y" {
		t.Fatalf("word motion over paste: got %q (%v)", got, err)
	}

	// Even if cursor is placed inside a token directly, insertRune does not split it.
	st := editState{}
	st.insertPaste(imageBlock("[#Image1]", "/t/a.png"))
	st.cursor = 4
	st.insertRune('X')
	if got := st.expandPastes(); got != "[#Image1:/t/a.png]X" {
		t.Fatalf("insert inside token: got %q", got)
	}
}
