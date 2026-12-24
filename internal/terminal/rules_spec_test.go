package terminal

import (
	_ "embed"
	"fmt"
	"strings"
	"testing"
)

//go:embed testdata/replace.txt
var replaceCases string

func TestReplacementMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(replaceCases), "\n")
	if len(rows) != 40 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		var out strings.Builder
		s := &selectionScreen{out: &out, width: func() int { return 20 }, height: func() int { return 8 }, cols: 20, rows: 8, located: true}
		w := &selectionWriter{s: s, dst: &out}
		fmt.Fprint(w, "1\n2\n3\n4\n")
		out.Reset()
		kind, rest, _ := strings.Cut(row, " ")
		if kind == "lines" {
			var lo, hi, size int
			if _, err := fmt.Sscan(rest, &lo, &hi, &size); err != nil {
				t.Fatal(row, err)
			}
			moved := w.replace(lo, hi, "7\n8\n9\n"[:2*size])
			if got := "[" + strings.Join(s.history, ", ") + "]"; !strings.HasSuffix(row, " "+got) || moved != size-(hi-lo) {
				t.Error(row, got, moved)
			}
			continue
		}
		s.located = rest[0] == '1'
		if rest[1] == '0' {
			s.view = []selectionRow{}
		}
		if rest[2] == '0' {
			s.settle()
		}
		if rest[3] == '0' {
			s.frameTop = 3 // the first line has left the screen
		}
		w.replace(0, 1, "7\n")
		if got := out.Len() > 0; got != (rest[5] == '1') || s.history[0] != "7" {
			t.Error(row, got, s.history)
		}
	}
}
