package terminal

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestMenusResizeWithoutKeystrokes(t *testing.T) {
	for _, name := range []string{"picker", "overlay"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				defer r.Close()
				defer w.Close()
				var out bytes.Buffer
				in := lineinput.New(r, &out)
				cols := 96
				resize := make(chan struct{}, 1)
				c := Client{
					ANSI: true, Out: &out, Resize: resize,
					Width: func() int { return cols },
					Raw:   func() (func(), error) { return func() {}, nil },
				}
				done := make(chan int, 1)
				label := "two " + strings.Repeat("日本語", 9)
				go func() {
					if name == "picker" {
						idx, _, _ := c.pickInteractive(t.Context(), in, "Choose", []pickerItem{
							{label: "one", search: "one"}, {label: label, search: "two"},
						})
						done <- idx
					} else {
						idx, _ := c.chooseOverlay(t.Context(), &out, in, "Confirm", []overlayChoice{{label: "one"}, {label: label}})
						done <- idx
					}
				}()
				synctest.Wait()
				if name == "picker" {
					io.WriteString(w, "o")
				}
				io.WriteString(w, "\x1b[B")
				synctest.Wait()
				for _, n := range []int{16, 37, 108} {
					out.Reset()
					cols = n
					resize <- struct{}{}
					synctest.Wait()
					_, frame, ok := strings.Cut(out.String(), "\033[J")
					plain := withoutSGR(frame)
					if !ok || !strings.Contains(plain, "two") || strings.Contains(plain, "▸ one") {
						t.Fatalf("selection lost after resize to %d: %q", n, plain)
					}
					if name == "picker" && !strings.Contains(plain, "Filter › o") {
						t.Fatalf("filter lost: %q", plain)
					}
					if name == "overlay" && !strings.HasSuffix(plain, "╰"+strings.Repeat("─", n-2)) {
						t.Fatalf("wrong border: %q", plain)
					}
					for line := range strings.SplitSeq(plain, "\r\n") {
						if lineinput.VisibleWidth(line) >= n {
							t.Fatalf("row overflow at %d: %q", n, line)
						}
					}
					if n == 108 && !strings.Contains(plain, label) {
						t.Fatal("widening did not restore full label")
					}
				}
				io.WriteString(w, "\r")
				if idx := <-done; idx != 1 {
					t.Fatalf("confirmed %d instead of the selected item", idx)
				}
			})
		})
	}
}

func TestSpinnerErasesReflowedLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		cols := 100
		s := startSpinnerWithWidth(&out, style{on: true}, true, "Thinking", time.Second, func() int { return cols })
		synctest.Wait()
		s.mu.Lock()
		out.Reset()
		cols = 14
		s.mu.Unlock()
		time.Sleep(time.Second)
		synctest.Wait()
		s.stop()
		_, redraw, ok := strings.Cut(out.String(), "\033[J")
		line, _, _ := strings.Cut(redraw, "\r")
		if !ok || !strings.HasPrefix(out.String(), "\r\033[2A") || lineinput.VisibleWidth(line) >= cols {
			t.Fatalf("spinner left wrapped rows: %q", out.String())
		}
	})
}

func TestToolHeadingsFitCurrentWidth(t *testing.T) {
	cols := 28
	c := Client{ANSI: true, Interactive: true, Width: func() int { return cols }}
	e := activity.Event{
		Item:  activity.Item{Number: 5, Kind: activity.Read, State: activity.Completed},
		Input: strings.Repeat("長い", 22), Agent: "claude/opus",
	}
	for _, parent := range []int{0, 1} {
		e.Parent = parent
		var b strings.Builder
		cols = 28
		c.progress(&b, e)
		lines := strings.Split(strings.TrimSuffix(withoutSGR(b.String()), "\n"), "\n")
		if len(lines) != 3 {
			t.Fatalf("parent=%d narrow expected 3 lines (heading, input, result), got:\n%s", parent, withoutSGR(b.String()))
		}
		if lineinput.VisibleWidth(lines[0]) > cols || strings.Contains(lines[0], "…") {
			t.Fatalf("parent=%d narrow heading overflowed or truncated: %q", parent, lines[0])
		}
		if !strings.Contains(lines[1], e.Input) {
			t.Fatalf("parent=%d narrow lost full input: %q", parent, lines[1])
		}
		if !strings.Contains(lines[2], "⎿ done") || lineinput.VisibleWidth(lines[2]) > cols {
			t.Fatalf("parent=%d narrow result not visible: %q", parent, lines[2])
		}
		b.Reset()
		cols = 148
		c.progress(&b, e)
		got := strings.TrimSuffix(withoutSGR(b.String()), "\n")
		if strings.Contains(got, "\n") || !strings.Contains(got, e.Input) || !strings.Contains(got, e.Agent) || !strings.Contains(got, "done") {
			t.Fatalf("parent=%d wide heading should stay one complete line: %q", parent, got)
		}
	}
}

func TestStreamingRulesUseCurrentWidth(t *testing.T) {
	var out bytes.Buffer
	cols := 129
	md := newMarkdownStream(&out, style{on: true}, func() int { return cols })
	md.Write("---\n")
	cols = 19
	md.Write("```" + strings.Repeat("長", 30) + "\n")
	cols = 35
	md.Write("```\n")
	cols = 2
	md.Write("```x\n```\n")
	cols = 101
	md.Write("---")
	md.Flush()
	lines := strings.Split(strings.TrimSuffix(withoutSGR(out.String()), "\n"), "\n")
	want := []int{129, 0, 19, 0, 1, 0, 101}
	if len(lines) != len(want) {
		t.Fatalf("unexpected lines: %q", lines)
	}
	for i, line := range lines {
		if w := lineinput.VisibleWidth(line); w != want[i] {
			t.Errorf("line %d: width %d, want %d: %q", i, w, want[i], line)
		}
	}
}

func TestTableReflowsWithoutLosingTextOrLeakingLinks(t *testing.T) {
	const url = "https://example.com/section"
	const doc = "| A | B |\n| --- | --- |\n| 甲 | **[日本語ABC](" + url + ")** |\n| Z |"
	for cols := 2; cols <= 80; cols++ {
		var out strings.Builder
		width := 100
		m := newMarkdownStream(&out, style{on: true}, func() int { return width })
		m.Write(doc)
		width = cols
		m.Flush()
		boxed := strings.Contains(out.String(), "┌")
		if boxed != (cols >= 11) {
			t.Fatalf("%d cols: unexpected layout %q", cols, out.String())
		}
		var contents strings.Builder
		var boxWidth int
		for line := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\n"), "\n") {
			plain := withoutSGR(osc8Seq.ReplaceAllString(line, ""))
			w := lineinput.VisibleWidth(plain)
			if boxWidth == 0 {
				boxWidth = w
			}
			if !utf8.ValidString(plain) || w > cols || (boxed && w != boxWidth) {
				t.Fatalf("%d cols: inconsistent table width %d (%d): %q", cols, w, boxWidth, line)
			}
			for cell := range strings.SplitSeq(line, "│") {
				if strings.Count(cell, "\x1b]8;;"+url+"\x1b\\") != strings.Count(cell, "\x1b]8;;\x1b\\") {
					t.Fatalf("%d cols: dangling link in %q", cols, line)
				}
			}
			for _, r := range plain {
				if !strings.ContainsRune(" │┌┬┐├┼┤└┴┘─|", r) {
					contents.WriteRune(r)
				}
			}
		}
		if got := contents.String(); got != "AB甲日本語ABC(example.com)Z" {
			t.Fatalf("%d cols: lost table text %q", cols, got)
		}
	}
}

func TestStreamRespectsSplitUTF8AndCRLF(t *testing.T) {
	const text = "##まとめ\r\n**[詳細] (https://example.com)**\r\n\r\n```md\n##コード\n```\n日本語"
	var out strings.Builder
	m := newMarkdownStream(&out, style{on: true}, nil)
	for i := range len(text) {
		m.Write(text[i : i+1])
	}
	m.Flush()
	if want := (Client{ANSI: true}).renderMarkdown(text) + "\n"; out.String() != want || !strings.Contains(out.String(), "##コード") {
		t.Fatalf("fragmented stream mismatch: %q, want %q", out.String(), want)
	}
}
