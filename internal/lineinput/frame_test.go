package lineinput

import (
	"strings"
	"testing"
)

func TestFramePatchesLeaveRulesAndUnchangedRowsAlone(t *testing.T) {
	var b strings.Builder
	e := Editor{ANSI: true, Chrome: true}
	p := e.BeginPending("› ", "Type")
	p.Draw(&b, 30, "old\nhint")
	if !strings.Contains(b.String(), "\033[J") {
		t.Fatal("first frame not cleared")
	}
	b.Reset()
	p.Draw(&b, 30, "old\nhint")
	if b.Len() != 0 {
		t.Fatalf("identical frame %q", b.String())
	}
	p.Draw(&b, 30, "new\nhint")
	if got := b.String(); got != "\r\033[2Bnew\033[K\r\033[2A\033[2C" {
		t.Fatalf("spinner %q", got)
	}
	b.Reset()
	p.st.setText("日本")
	p.Draw(&b, 30, "new\nhint")
	if got := b.String(); got != "\r› 日本\033[K\r\033[6C" {
		t.Fatalf("input %q", got)
	}
	b.Reset()
	p.st.cursor--
	p.Draw(&b, 30, "new\nhint")
	if b.String() != "\r\033[4C" {
		t.Fatalf("cursor %q", b.String())
	}
	b.Reset()
	p.Clear(&b, 30)
	p.Draw(&b, 30, "new\nhint")
	if strings.Count(b.String(), "\033[J") != 1 {
		t.Fatalf("cleared the same area twice: %q", b.String())
	}
	if got := strings.Count(b.String(), "─"); got != 60 {
		t.Fatal("rules missing after clear", got)
	}
}
func TestFrameReflowsOnLayoutChanges(t *testing.T) {
	f := editFrame{width: 4, rows: 2, visible: "1234\r\nhint"}
	for _, old := range []editFrame{
		{width: 5, rows: 2},
		{width: 4, rows: 3},
		{width: 4, rows: 2, visible: "12\r\n12345"},
		{width: 4, rows: 2, visible: "\t\r\nhint"},
		{width: 4, rows: 2, visible: "12345"},
	} {
		if got := f.patch(old, "full"); got != "full" {
			t.Fatal(old, got)
		}
	}
	old := f
	old.visible = "ab\r\nhint"
	if got := f.patch(old, "full"); got != "\r1234\r" {
		t.Fatalf("erased final cell: %q", got)
	}
	old.rows = 1
	old.visible = "1"
	empty := editFrame{width: 4, rows: 1}
	if got := empty.patch(old, "full"); got != "\r\033[K\r" {
		t.Fatalf("empty %q", got)
	}
	long := editFrame{width: 4, rows: 40, visible: "1" + strings.Repeat("\r\nx", 39)}
	old = long
	old.visible = "2" + long.visible[1:]
	if long.patch(old, "full") != "full" {
		t.Fatal("long reflow")
	}
	if (editFrame{visible: "x"}).patch(editFrame{}, "full") != "full" {
		t.Fatal("invalid geometry")
	}
}
