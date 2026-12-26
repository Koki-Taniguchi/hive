package terminal

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestPopupFiltersPathsWithControlCharacters(t *testing.T) {
	c := Client{}
	files := func(string) []string {
		return []string{
			"audit_clean.txt",
			"audit\x1b[2J.txt",
			"audit\x07bell.txt",
			"audit\x7fdel.txt",
			"audit\u009bcsi.txt",
			"audit\u202ebidi.txt",
			"audit\nnewline.txt",
		}
	}

	for _, prefix := range []string{"@audit", "/mention audit", "/diff --path audit"} {
		t.Run(prefix, func(t *testing.T) {
			p := c.popup(dialogue{dir: "/repo", provider: "codex"}, prefix, files)
			if len(p.Items) != 1 {
				t.Fatalf("prefix %q: got %d items (%+v), want only audit_clean.txt", prefix, len(p.Items), p.Items)
			}
			if !strings.Contains(p.Items[0].Label, "audit_clean.txt") {
				t.Fatalf("prefix %q: got %+v", prefix, p.Items[0])
			}
			for _, it := range p.Items {
				if strings.Contains(it.Label, "\x1b") || strings.Contains(it.Insert, "\x1b") || strings.Contains(it.Description, "\x1b") {
					t.Fatalf("prefix %q leaked ESC in item %+v", prefix, it)
				}
			}
		})
	}

	// End-to-end render through lineinput.Editor must not emit the sequence from the filename.
	var out bytes.Buffer
	ed := &lineinput.Editor{
		Reader: lineinput.New(strings.NewReader("@audit\x03"), &out),
		Out:    &out,
		Raw:    func() (func(), error) { return func() {}, nil },
		Width:  func() int { return 80 },
		ANSI:   true,
		Popup: func(prefix string) lineinput.Popup {
			return c.popup(dialogue{dir: "/repo", provider: "codex"}, prefix, files)
		},
	}
	if _, err := ed.Edit(t.Context(), "> "); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b[2J") {
		t.Fatalf("terminal output contained filename CSI sequence: %q", out.String())
	}
}
