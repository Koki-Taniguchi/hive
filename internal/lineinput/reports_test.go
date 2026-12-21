package lineinput

import (
	"io"
	"strings"
	"testing"
)

func TestMouseAndCursorReports(t *testing.T) {
	for _, tc := range []struct {
		seq  string
		want Key
	}{
		{"<0;13;7M", Key{Kind: KeyMouse, X: 12, Y: 6}},
		{"<32;5;20M", Key{Kind: KeyMouse, X: 4, Y: 19, Button: 32}},
		{"<0;5;21m", Key{Kind: KeyMouse, X: 4, Y: 20, Release: true}},
		{"<64;1;2M", Key{Kind: KeyMouse, Y: 1, Button: 64}},
		{"8;99R", Key{Kind: KeyPosition, X: 98, Y: 7}},
		{"1;1R", Key{Kind: KeyPosition}},
		{"1;2M", Key{}}, {"<999;1;1M", Key{}}, {"<1;0;1M", Key{}}, {"1;-2R", Key{}}, {"<1;1;1;2m", Key{}}, {"<1;1;1X", Key{}}, {"", Key{}},
	} {
		if got := parseCSI(tc.seq); got != tc.want {
			t.Errorf("%q = %#v, want %#v", tc.seq, got, tc.want)
		}
	}
	if !completeKey([]byte("\033[" + strings.Repeat(";", 32))) {
		t.Fatal("never completing an invalid CSI")
	}
	called := 0
	e := Editor{OnEvent: func(Key) bool { called++; return true }}
	p := e.BeginPending("", "")
	if !p.HandleEvent(Key{Kind: KeyMouse}) {
		t.Fatal("pointer not handled")
	}
	p.Press(Key{Kind: KeyPasteStart})
	if p.HandleEvent(Key{Kind: KeyMouse}) || called != 1 {
		t.Fatal("handled a pasted mouse sequence")
	}
}

type frameCapture struct {
	strings.Builder
	visible      string
	cursor, rows int
}

func (f *frameCapture) WriteFrame(text, visible string, cursor, rows int) {
	f.WriteString(text)
	f.visible, f.cursor, f.rows = visible, cursor, rows
}

func TestFrameWriterSeparatesSelectionFromCursorMoves(t *testing.T) {
	w := &frameCapture{}
	ed := Editor{Out: w, ANSI: true, Chrome: true, Reader: New(strings.NewReader("\033[2;3Rhi\r"), io.Discard), Raw: func() (func(), error) { return func() {}, nil }, OnEvent: func(k Key) bool { return k.Kind == KeyPosition }}
	p := ed.BeginPending("› ", "")
	p.Draw(w, 16, "footer")
	if strings.Contains(w.visible, "\033[J") || w.cursor != 1 || w.rows != 4 || !strings.Contains(w.visible, "footer") {
		t.Fatal(w.visible, w.cursor, w.rows)
	}
	p.Clear(w, 16)
	if w.visible != "" || w.rows != 0 {
		t.Fatal(w.visible, w.rows)
	}
	got, err := ed.Edit(t.Context(), "› ")
	if got != "hi" || err != nil {
		t.Fatal(got, err)
	}
}
