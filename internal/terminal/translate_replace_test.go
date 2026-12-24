package terminal

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// testTerminal shows what a user sees: the cells after every cursor movement.
type testTerminal struct {
	mu      sync.Mutex
	cols    int
	cells   [][]string // wide characters leave the next cell empty
	x, y    int
	wrap    bool // the next character starts a new row
	saved   [2]int
	main    [][]string // while the alternate screen is on
	mainAt  [2]int
	asked   []lineinput.Key // replies with the cursor position
	wide    rune            // takes one cell more than RuneWidth
	unknown []string
}

func newTestTerminal(cols, rows int) *testTerminal {
	s := &testTerminal{cols: cols}
	for range rows {
		s.cells = append(s.cells, make([]string, cols))
	}
	return s
}

var cursor = regexp.MustCompile("^\x1b[78]")
var csi = regexp.MustCompile(`^\x1b\[([?0-9;:]*)([A-Za-z])`)
var osc = regexp.MustCompile("^\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)")

func (s *testTerminal) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		if m := csi.FindSubmatch(p); m != nil {
			s.control(string(m[1]), m[2][0])
			p = p[len(m[0]):]
			continue
		}
		if m := cursor.Find(p); m != nil {
			if m[1] == '7' {
				s.saved = [2]int{s.x, s.y}
			} else {
				s.x, s.y = s.saved[0], s.saved[1]
			}
			p = p[len(m):]
			continue
		}
		if m := osc.Find(p); m != nil {
			p = p[len(m):]
			continue
		}
		r, size := utf8.DecodeRune(p)
		p = p[size:]
		switch r {
		case '\r':
			s.x, s.wrap = 0, false
		case '\n':
			s.x, s.wrap = 0, false
			s.down()
		default:
			s.put(r)
		}
	}
	return n, nil
}

func (s *testTerminal) down() {
	if s.y++; s.y == len(s.cells) {
		s.y--
		s.cells = append(s.cells[1:], make([]string, s.cols))
	}
}

func (s *testTerminal) put(r rune) {
	w := lineinput.RuneWidth(r)
	if w == 0 {
		return
	}
	if r == s.wide {
		w++
	}
	if s.wrap || s.x+w > s.cols {
		s.x, s.wrap = 0, false
		s.down()
	}
	s.cells[s.y][s.x] = string(r)
	for i := 1; i < w; i++ {
		s.cells[s.y][s.x+i] = ""
	}
	if s.x += w; s.x >= s.cols {
		s.x, s.wrap = s.cols-1, true
	}
}

func (s *testTerminal) control(args string, op byte) {
	n, _ := strconv.Atoi(args)
	count, rows := max(1, n), len(s.cells)
	if op != 'm' && op != 'h' && op != 'l' {
		s.wrap = false
	}
	blank := func(k int) [][]string {
		out := make([][]string, k)
		for i := range out {
			out[i] = make([]string, s.cols)
		}
		return out
	}
	switch op {
	case 'A':
		s.y = max(0, s.y-count)
	case 'B':
		s.y = min(rows-1, s.y+count)
	case 'C':
		s.x = min(s.cols-1, s.x+count)
	case 'H':
		row, col, _ := strings.Cut(args, ";")
		s.y, _ = strconv.Atoi(row)
		s.x, _ = strconv.Atoi(col)
		s.y, s.x = max(1, s.y)-1, max(1, s.x)-1
	case 'h', 'l':
		if args != "?1049" {
			break
		}
		if op == 'h' {
			s.main, s.mainAt, s.cells = s.cells, [2]int{s.x, s.y}, blank(rows)
		} else {
			s.cells, s.x, s.y = s.main, s.mainAt[0], s.mainAt[1]
		}
	case 'G':
		s.x = min(s.cols, count) - 1
	case 'J':
		clear(s.cells[s.y][s.x:])
		for y := s.y + 1; y < rows; y++ {
			clear(s.cells[y])
		}
	case 'K':
		clear(s.cells[s.y][s.x:])
	case 'L':
		count = min(count, rows-s.y)
		s.cells = slices.Insert(s.cells, s.y, blank(count)...)[:rows]
	case 'M':
		count = min(count, rows-s.y)
		s.cells = append(slices.Delete(s.cells, s.y, s.y+count), blank(count)...)
	case 'n':
		s.asked = append(s.asked, lineinput.Key{Kind: lineinput.KeyPosition, X: s.x, Y: s.y})
	case 'm':
	default:
		s.unknown = append(s.unknown, args+string(op))
	}
}

func (s *testTerminal) screen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.unknown) > 0 {
		return []string{"unknown control " + strings.Join(s.unknown, " ")}
	}
	out := make([]string, len(s.cells))
	for i, row := range s.cells {
		var b strings.Builder
		for x := 0; x < len(row); x++ {
			if row[x] == "" {
				b.WriteByte(' ')
				continue
			}
			b.WriteString(row[x])
			r, _ := utf8.DecodeRuneInString(row[x])
			x += lineinput.RuneWidth(r) - 1
		}
		out[i] = strings.TrimRight(b.String(), " ")
	}
	return out
}

// answer delivers the replies to all position queries.
func (s *testTerminal) answer(selection *selectionScreen) {
	s.mu.Lock()
	asked := s.asked
	s.asked = nil
	s.mu.Unlock()
	for _, k := range asked {
		selection.handle(k)
	}
}

func recordedOn(term *testTerminal) (Client, *selectionScreen) {
	c := Client{ANSI: true, Interactive: true, Out: term, Err: term, HasInput: func() bool { return false },
		Width: func() int { return term.cols }, Height: func() int { return len(term.cells) },
		Raw: func() (func(), error) { return func() {}, nil }, CopySelection: func(string) {}}
	selection := c.trackSelection() // replaces the streams of c
	return c, selection
}

func composerOn(term *testTerminal) (Client, Client, *selectionScreen) {
	c, selection := recordedOn(term)
	ed := &lineinput.Editor{Reader: lineinput.New(strings.NewReader(""), io.Discard), Raw: selection.enable, Out: c.Out, ANSI: true, Chrome: true}
	return c, c.withComposer(ed), selection
}

func (b *busyComposer) tick() { b.poll(func() bool { return false }, false, nil) }

// Whatever is printed around a passage, the rows above the input box must be
// the end of the transcript with the translation in place.
func TestReplacedReasoningKeepsTheScreenProperty(t *testing.T) {
	var replaced, unpainted int
	testprop.Config{Cases: 1500, Seed: 5}.Check(t, func(seed int64) bool {
		r := rand.New(rand.NewSource(seed))
		term := newTestTerminal(24, 9+r.Intn(16))
		var want []string // rows
		for i := range r.Intn(12) {
			want = append(want, fmt.Sprintf("$ earlier %d", i))
			fmt.Fprintln(term, want[i])
		}
		base, c, selection := composerOn(term)
		panel := c.composer()
		type shown struct {
			at   *original
			rows []string
			line int // in want
		}
		var pending []shown
		var translated []string // rows
		gone := map[string]bool{}
		answers := r.Intn(8) > 0
		text := func() string {
			alphabet := []rune("abc 推論です。xyz")
			line := []rune{'>'}
			for range r.Intn(40) {
				line = append(line, alphabet[r.Intn(len(alphabet))])
			}
			return string(append(line, '<'))
		}
		add := func(line string) {
			for _, row := range wrapSelection(nil, line, term.cols) {
				want = append(want, strings.TrimRight(row.text, " "))
			}
		}
		passageRows := func(name string) (rows []string) {
			for i := range 1 + r.Intn(7) {
				rows = append(rows, fmt.Sprintf("%s %d", name, i))
			}
			return rows
		}
		for step := range 40 {
			switch r.Intn(9) {
			case 0, 1:
				line := text()
				w := c.Out
				if r.Intn(2) == 0 {
					w = c.Err
				}
				fmt.Fprintf(w, "\033[31m%s\033[0m\n", line)
				add(line)
			case 2, 3:
				rows := passageRows(fmt.Sprintf("original %d", step))
				at := c.Err.(*busyOutput).show(strings.Join(rows, "\n")+"\n", "2", func(s string) string { return s })
				pending = append(pending, shown{at, rows, len(want)})
				want = append(want, rows...)
			case 4, 5:
				if len(pending) == 0 {
					continue
				}
				n := 1
				for n < len(pending) && pending[n].at.seq == pending[n-1].at.seq+1 && r.Intn(2) == 0 {
					if pending[n].line != pending[n-1].line+len(pending[n-1].rows) {
						t.Error("joined passages with other output in between")
					}
					n++
				}
				first, last := pending[0], pending[n-1]
				pending = pending[n:]
				if r.Intn(6) == 0 {
					continue // no translation arrived
				}
				rows := passageRows(fmt.Sprintf("訳文 %d", step))
				if !panel.replace(passage{text: strings.Join(rows, "\n") + "\n", from: first.at, to: last.at}) {
					t.Error("not recorded")
				}
				translated = append(translated, rows...)
				for _, p := range want[first.line : last.line+len(last.rows)] {
					gone[p] = true
				}
				if selection.settled > first.at.first { // the screen stays as it is
					unpainted++
					break
				}
				replaced++
				end := last.line + len(last.rows)
				want = slices.Replace(want, first.line, end, rows...)
				for i := range pending {
					pending[i].line += len(rows) - (end - first.line)
				}
			case 6:
				panel.setStatus(strings.Repeat("status", r.Intn(2)))
				lines := r.Intn(4)
				if r.Intn(4) == 0 {
					lines = r.Intn(30) // may not fit on the screen
				}
				panel.setWorkerLines(make([]string, lines))
			case 7:
				panel.suspend()
				fmt.Fprintln(base.Err, "approve?")
				want = append(want, "approve?")
				choices := 2 + r.Intn(3)
				menu := &rawMenu{out: base.Err, width: base.width, rows: func(int) []string { return make([]string, choices) }}
				menu.render()
				choices++
				menu.render()
				menu.clear()
				fmt.Fprintln(base.Err, "allowed")
				want = append(want, "allowed")
				panel.resume()
			case 8:
				panel.tick()
			}
			if answers && r.Intn(3) > 0 { // some replies are late
				term.answer(selection)
			}
		}
		panel.setWorkerLines(nil)
		panel.tick()
		if answers {
			term.answer(selection)
		}
		var history []string // rows that are translations
		for _, line := range selection.history {
			if gone[line] {
				t.Logf("seed %d: %q is still in the history", seed, line)
				return false
			}
			if strings.HasPrefix(line, "訳文") {
				history = append(history, line)
			}
		}
		if !slices.Equal(history, translated) {
			t.Logf("seed %d: history %q, not %q", seed, history, translated)
			return false
		}
		got := term.screen()
		top := slices.IndexFunc(got, func(row string) bool { return strings.HasPrefix(row, "────") })
		if top < 0 || top > len(want) || !slices.Equal(got[:top], want[len(want)-top:]) {
			t.Logf("seed %d\nscreen\n%s\nwant\n%s", seed, strings.Join(got, "\n"), strings.Join(want, "\n"))
			return false
		}
		if answers && selection.frameTop != top {
			t.Logf("seed %d: the input box is at row %d, not %d", seed, top, selection.frameTop)
			return false
		}
		return true
	})
	if replaced < 1000 || unpainted < 100 {
		t.Fatalf("replaced %d, unpainted %d", replaced, unpainted)
	}
}

// replacedTurn is translatedTurn with the input box of an interactive session.
func replacedTurn(t *testing.T, term *testTerminal, confirm func(Client) agent.Decision, run func(h host.Events, answer func(original, translation string), screen func() string), setup ...func(*selectionScreen)) string {
	t.Helper()
	base, c, selection := composerOn(term)
	for _, f := range setup {
		f(selection)
	}
	c.Settings = japaneseSettings
	screen := func() string {
		time.Sleep(2 * busyPollInterval)
		synctest.Wait()
		term.answer(selection)
		return strings.Join(term.screen(), "\n")
	}
	calls := make(chan translationCall, 16)
	c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Translate {
			call := translationCall{*q.Value, make(chan string)}
			calls <- call
			text, err := call.reply(ctx)
			return host.Response{Translation: &usecase.Translation{Text: text}}, err
		}
		screen()
		run(h, func(original, translation string) {
			t.Helper()
			synctest.Wait()
			for range len(calls) { // several run at once
				if call := <-calls; call.text == original {
					call.answer <- translation
					return
				} else {
					calls <- call
				}
			}
			t.Errorf("not translating %q", original)
		}, screen)
		return host.Response{}, io.EOF
	})
	ev, stop := c.startBusyQueue(t.Context(), scriptedLines(""), host.Events{Confirm: func(context.Context, agent.Approval) agent.Decision { return confirm(base) }}, nil)
	q := host.Request{Op: host.Send, Submit: usecase.Submit{Project: "/p", Thread: "t", Key: "k", Provider: "claude", Model: "opus", Text: "go"}}
	_, _ = c.call(t.Context(), q, false, &ev)
	stop()
	return strings.Join(term.screen(), "\n")
}

func TestTranslationReplacesTheOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got := replacedTurn(t, newTestTerminal(60, 40), nil, func(h host.Events, answer func(string, string), screen func() string) {
			h.Thinking("Checking files.\n\nThen tests.\n\n")
			h.Narration("Reading the tests next.\n\n")
			bash(h, activity.Running)
			if s := screen(); !strings.Contains(s, "  │ Checking files.\n  │\n  │ Then tests.\n  │\n  │ Reading the tests next.\n") {
				t.Error("the original must not wait\n" + s)
			}
			answer("Checking files.\n\nThen tests.", "ファイルを確認します。\n\n次は\nテストです。")
			answer("Reading the tests next.", "次にテストを読みます。")
			screen()
			bash(h, activity.Completed)
			h.Activity(activity.Event{Parent: 1, Agent: "codex/gpt", Tool: "thinking", Output: "Reading.", Delta: true})
			h.Activity(activity.Event{Parent: 1, Agent: "codex/gpt", Tool: "thinking", Output: "Done.", Delta: true})
			h.Thinking("Good.\n\n")
			h.Text("| a |\n| - |\n")
			answer("Reading.", "読んでいます。")
			answer("Done.", "終わりました。")
			answer("Good.", "順調です。") // also inside a reply
			h.Text("| b |\n\nend\n")
			if s := screen(); strings.Count(s, "順調です。") != 1 {
				t.Error(s)
			}
		})
		inOrder(t, got,
			"💭 claude/opus · thinking\n  │ ファイルを確認します。\n  │\n  │ 次は\n  │ テストです。\n  │\n  │ 次にテストを読みます。\n",
			"ls",
			"  ├─ 💭 codex/gpt · 読んでいます。\n  ├─ 💭 codex/gpt · 終わりました。\n",
			"💭 claude/opus · thinking\n  │ 順調です。\n",
			"┌", "a", "b", "└", "end")
		for _, left := range []string{"Checking", "Then", "Reading", "Done", "Good", "Japanese"} {
			if strings.Contains(got, left) {
				t.Errorf("%s left in\n%s", left, got)
			}
		}
	})
}

func TestTranslationAfterAnApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		confirm func(Client) agent.Decision
		typed   bool
	}{
		"menu": {func(c Client) agent.Decision {
			menu := &rawMenu{out: c.Err, width: c.width, rows: func(int) []string { return []string{"Approve?", "yes", "no"} }}
			menu.render()
			menu.render()
			menu.clear()
			fmt.Fprintln(c.Err, "Allowed")
			return agent.Decision{Allow: true}
		}, false},
		// The echo of a typed answer moves the rows in an unknown way.
		"typed": {func(c Client) agent.Decision {
			fmt.Fprint(c.Err, "Answer > ")
			line, err := c.readAnswer(t.Context(), echoedLine{c.Out.(*selectionWriter).dst, "yes"})
			return agent.Decision{Allow: err == nil && line == "yes"}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := replacedTurn(t, newTestTerminal(60, 30), tc.confirm, func(h host.Events, answer func(string, string), screen func() string) {
					h.Thinking("Why.\n")
					if !h.Confirm(t.Context(), agent.Approval{Action: "Bash"}).Allow {
						t.Error("denied")
					}
					// Nothing separates this from the prompt of a typed answer.
					h.Thinking("We should inspect the parser before making any change.\n\n")
					bash(h, activity.Running)
					screen()
					answer("Why.", "理由。")
					answer("We should inspect the parser before making any change.", "変更前にパーサーを調べます。")
					screen()
				})
				if tc.typed {
					inOrder(t, got, "Why.\n", "Answer > yes\n", "変更前にパーサーを調べます。\n", "ls")
				}
				if strings.Contains(got, "We should") || strings.Count(got, "変更前") != 1 || strings.Contains(got, "Why.") != tc.typed || strings.Contains(got, "理由。") == tc.typed || strings.Contains(got, "Japanese") || strings.Contains(got, "Allowed") == tc.typed {
					t.Fatal(got)
				}
			})
		})
	}
}

type scriptedLines string

func (s scriptedLines) ReadLine(context.Context) (string, error) { return string(s), nil }

type echoedLine struct {
	term io.Writer
	text string
}

func (l echoedLine) ReadLine(context.Context) (string, error) {
	fmt.Fprintln(l.term, l.text)
	return l.text, nil
}

// scrolledBack shows everything that the wheel reaches.
func scrolledBack(s *selectionScreen, term *testTerminal) string {
	var pages []string
	for range 100 {
		s.handle(lineinput.Key{Kind: lineinput.KeyMouse, Button: 64})
		pages = append(pages, strings.Join(term.screen(), "\n"))
	}
	s.handle(lineinput.Key{Kind: lineinput.KeyEscape})
	return strings.Join(pages, "\n")
}

func TestTranslationOfReasoningOffScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		term := newTestTerminal(60, 14)
		var selection *selectionScreen
		got := replacedTurn(t, term, nil, func(h host.Events, answer func(string, string), screen func() string) {
			h.Thinking("Why.\n\n")
			h.Text(strings.Repeat("row\n\n", 20))
			screen()
			answer("Why.", "理由。")
			if s := screen(); strings.Contains(s, "理由。") {
				t.Error("changed the screen\n" + s)
			}
			bash(h, activity.Running)
			screen()
		}, func(s *selectionScreen) { selection = s })
		inOrder(t, got, "row", "ls")
		all := scrolledBack(selection, term)
		if strings.Contains(got, "Japanese") || strings.Contains(got, "理由。") || strings.Contains(all, "Why.") || !strings.Contains(all, "thinking\n  │ 理由。\n") {
			t.Fatalf("%s\nscrolled back\n%s", got, all)
		}
	})
}

// A block of reasoning can be taller than the window, and so can its translation.
func TestTranslationTallerThanTheScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		term := newTestTerminal(60, 14)
		var selection *selectionScreen
		got := replacedTurn(t, term, nil, func(h host.Events, answer func(string, string), screen func() string) {
			var lines []string
			for i := range 30 {
				lines = append(lines, fmt.Sprintf("Why %d.", i))
			}
			original := strings.Join(lines, "\n")
			h.Thinking(original + "\n\n")
			bash(h, activity.Running)
			screen()
			lines = nil
			for i := range 25 {
				lines = append(lines, fmt.Sprintf("理由%d。", i))
			}
			answer(original, strings.Join(lines, "\n"))
			screen()
		}, func(s *selectionScreen) { selection = s })
		inOrder(t, got, "│ 理由23。\n", "│ 理由24。\n", "ls")
		all := scrolledBack(selection, term)
		if strings.Contains(got+all, "Why ") || strings.Contains(got, "Japanese") || strings.Contains(got, "理由0。") || !strings.Contains(all, "thinking\n  │ 理由0。\n  │ 理由1。\n") {
			t.Fatalf("%s\nscrolled back\n%s", got, all)
		}
	})
}

func TestReplaceKeepsTheRestOfTheHistory(t *testing.T) {
	var out strings.Builder
	cols := 20
	s := &selectionScreen{out: &out, width: func() int { return cols }, height: func() int { return 8 }, cols: cols, rows: 8, located: true}
	w := &selectionWriter{s: s, dst: &out}
	fmt.Fprint(w, "one\ntwo\n\033[31mthree\n")
	first := w.nextLine() - 2
	check := func(name string, moved int, painted bool, history ...string) {
		t.Helper()
		size := 0
		for _, line := range s.history {
			size += len(line)
		}
		if painted != (out.Len() > 0) || painted != (s.settled <= first) || s.size != size || len(history) > 0 && !slices.Equal(s.history, history) {
			t.Error(name, moved, out.String(), s.settled, s.size, size, s.history)
		}
		out.Reset()
	}
	out.Reset()
	check("painted", w.replace(first, first+1, "a\nb\n"), true, "one", "a", "b", "\033[31mthree")
	if moved := w.replace(first, first+2, "two\n"); moved != -1 {
		t.Error(moved)
	}
	out.Reset()

	// The screen stays as it is, but the scroll view gets the text.
	unpainted := func(name, text string) {
		t.Helper()
		old := s.history[first-s.base]
		s.settled = 0
		moved := w.replace(first, first+1, text)
		if !strings.HasPrefix(strings.Join(s.history[first-s.base:], "\n")+"\n", text) || s.settled != first+1+moved {
			t.Error(name, moved, s.settled, s.history)
		}
		check(name, moved, false)
		w.replace(first, first+1+moved, old+"\n")
		s.settled = 0
		out.Reset()
	}
	unpainted("wider than the screen", strings.Repeat("x", 21)+"\n")
	unpainted("of unknown width", strings.Repeat("x", 19)+"⚠\ufe0f\n")
	unpainted("of unknown width in new terminals", strings.Repeat("x", 19)+"☰\n")
	unpainted("of unknown width in Hindi", strings.Repeat("x", 18)+"का\n")
	unpainted("of unknown width after a tab", "\t⚠\ufe0f"+strings.Repeat("x", 11)+"\n")
	cols--
	unpainted("while the screen changes its size", "a\n")
	cols++
	s.located = false
	unpainted("at an unknown position", "a\n")
	s.located = true
	s.snapshot()
	unpainted("behind the scroll view", "a\n")
	s.view = nil
	fmt.Fprint(w, strings.Repeat("x", 19)+"🎉\n")
	out.Reset()
	unpainted("above a row of unknown width", "a\n")
	s.settle()
	if moved := w.replace(first, first+1, "a\nb\n"); moved != 1 || out.Len() > 0 || s.settled != s.base+len(s.history) {
		t.Error("before a loss of position", moved, out.String(), s.settled)
	}

	ignored := func(name, text string) {
		t.Helper()
		before := slices.Clone(s.history)
		if moved := w.replace(first, first+1, text); moved != 0 || !slices.Equal(s.history, before) {
			t.Error(name)
		}
	}
	ignored("nothing to show", "")
	first = w.nextLine()
	fmt.Fprint(w, "x\n")
	fmt.Fprint(w, strings.Repeat("x", maxSelectionBytes+1)+"\n")
	ignored("dropped after a long line", "a\n")
	first = w.nextLine()
	fmt.Fprint(w, strings.Repeat("x\n", maxSelectionLines+1))
	ignored("dropped from a long transcript", "a\n")
	first = w.nextLine()
	fmt.Fprint(w, "x\n")
	fmt.Fprint(w, "\033[2J\033[H")
	ignored("cleared", "a\n")
}

// The view shows a frozen copy, so a translation waits until it is closed.
func TestTranslationWaitsForTheScrollView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		term := newTestTerminal(60, 14)
		var selection *selectionScreen
		got := replacedTurn(t, term, nil, func(h host.Events, answer func(string, string), screen func() string) {
			h.Text(strings.Repeat("row\n\n", 9))
			h.Thinking("Why.\n\n")
			bash(h, activity.Running)
			screen()
			selection.handle(lineinput.Key{Kind: lineinput.KeyMouse, Button: 64})
			answer("Why.", "理由。")
			if s := screen(); strings.Contains(s, "理由。") || !selection.overlay {
				t.Error("changed the view\n" + s)
			}
			selection.handle(lineinput.Key{Kind: lineinput.KeyEscape})
			time.Sleep(2 * translationRetry) // nothing else happens in the turn
			if s := screen(); !strings.Contains(s, "thinking\n  │ 理由。\n") {
				t.Error("still the original\n" + s)
			}
		}, func(s *selectionScreen) { selection = s })
		if strings.Contains(got, "Why.") || strings.Contains(got, "Japanese") {
			t.Fatal(got)
		}
	})
}

// The screen behind the view stays as it is, because the turn is over.
func TestTranslationAtTheEndOfATurnWithoutAReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var selection *selectionScreen
		got := replacedTurn(t, newTestTerminal(60, 24), nil, func(h host.Events, answer func(string, string), screen func() string) {
			h.Text(strings.Repeat("row\n\n", 9))
			h.Thinking("Why.\n\n")
			bash(h, activity.Running)
			screen()
			selection.handle(lineinput.Key{Kind: lineinput.KeyMouse, Button: 64})
			answer("Why.", "理由。")
			synctest.Wait()
		}, func(s *selectionScreen) { selection = s })
		if all := strings.Join(selection.history, "\n"); strings.Contains(got, "Japanese") || strings.Contains(all, "Why.") || !strings.Contains(all, "理由。") {
			t.Fatal(got, all)
		}
	})
}

func TestLatePositionReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		term := newTestTerminal(20, 12)
		fmt.Fprint(term, "$ hive\n")
		_, c, s := composerOn(term)
		panel := c.composer()
		reply := func() lineinput.Key {
			t.Helper()
			if len(term.asked) != 1 {
				t.Fatal(term.asked)
			}
			k := term.asked[0]
			term.asked = nil
			return k
		}
		waiting := func() bool { return (&selectionWriter{s: s}).waiting() }
		correct := func(name string) {
			t.Helper()
			if top := slices.Index(term.screen(), strings.Repeat("─", 20)); !s.located || waiting() || s.frameTop != top {
				t.Fatal(name, s.located, s.frameTop, top)
			}
		}
		first := reply()
		fmt.Fprint(c.Out, strings.Repeat("row\n", 2))
		panel.setWorkerLines(make([]string, 5)) // scrolls the screen as well
		panel.tick()
		if waiting() {
			t.Fatal("waits for a terminal that never answered")
		}
		s.handle(first)
		correct("after output")

		panel.suspend()
		panel.resume()
		old := reply()
		panel.suspend()
		fmt.Fprint(c.Out.(*busyOutput).dst, "row\n")
		panel.setWorkerLines(nil)
		panel.resume()
		s.handle(old)
		if s.located || !waiting() {
			t.Fatal("took an old reply for the new one")
		}
		s.handle(reply())
		correct("after two dialogs")
		s.handle(old)
		correct("after a repeated reply")

		panel.suspend()
		panel.resume()
		lost := reply()
		time.Sleep(time.Second)
		panel.suspend()
		panel.resume() // asks again, but does not wait any longer
		lost = reply()
		time.Sleep(time.Second)
		if waiting() {
			t.Fatal("waits forever")
		}
		s.handle(lost)
		correct("after a slow reply")
	})
}

// A draft can take more rows than the editor knows, and clearing it then
// leaves some of them.
func TestTranslationWithADraftOfUnknownHeight(t *testing.T) {
	term := newTestTerminal(30, 24)
	term.wide = '☰'
	_, c, s := composerOn(term)
	panel := c.composer()
	show := func(line string) *original {
		at := c.Err.(*busyOutput).show(line+"\n", "2", func(s string) string { return s })
		fmt.Fprintln(c.Out, "after "+line)
		panel.tick()
		term.answer(s)
		return at
	}
	first := show("first")
	panel.form.Recall(strings.Repeat("x", 27) + "☰")
	panel.dirty = true
	panel.tick()
	term.answer(s)
	if panel.waiting() || !panel.replace(passage{text: "FIRST\n", from: first, to: first}) || strings.Contains(strings.Join(term.screen(), "\n"), "FIRST") || !strings.Contains(strings.Join(s.history, "\n"), "FIRST") {
		t.Error("replaced rows at an uncertain position")
	}
	panel.form.Press(lineinput.Key{Kind: lineinput.KeyEscape})
	panel.dirty = true
	panel.tick()
	term.answer(s)
	second := show("second")
	if !panel.replace(passage{text: "SECOND\n", from: second, to: second}) {
		t.Error("did not find the position again")
	}
	rows := term.screen()
	if rows[s.frameTop-1] != "after second" {
		t.Error("the input box is not at row", s.frameTop)
	}
	got := strings.Join(rows, "\n")
	if !strings.HasPrefix(got, "first\nafter first\n") || !strings.Contains(got, "\nSECOND\nafter second\n───") || strings.Contains(got, "\nsecond\n") {
		t.Error(got)
	}
}

func TestMenusLeavePositionRepliesToTheInputBox(t *testing.T) {
	term := newTestTerminal(20, 12)
	c, s := recordedOn(term)
	s.query = true
	c.Err.(*selectionWriter).WriteFrame("", "x", 0, 1)
	k := term.asked[0]
	term.asked = nil
	menu := c.showMenu(lineinput.New(strings.NewReader(fmt.Sprintf("\033[3;%dRx", k.X+1)), io.Discard), c.Err, func(int) []string { return []string{"one", "two"} })
	if k, err := menu.Next(t.Context()); err != nil || k.Rune != 'x' || !s.located || s.frameTop != 2 {
		t.Fatal(k, err, s.located, s.frameTop)
	}
	term.cols--
	menu.render()
	if len(term.asked) != 0 || !s.query {
		t.Fatal("a typed answer may follow")
	}
}

// HIVE_COPY_ON_SELECT=0 keeps the input box but not the record of the rows.
func TestTranslationWithoutTheRecordedScreen(t *testing.T) {
	term := newTestTerminal(40, 12)
	c := Client{ANSI: true, Out: term, Err: term, HasInput: func() bool { return false }, Width: func() int { return term.cols }, Raw: func() (func(), error) { return func() {}, nil }}
	c = c.withComposer(&lineinput.Editor{Reader: lineinput.New(strings.NewReader(""), io.Discard), Raw: c.Raw, Out: c.Out, ANSI: true, Chrome: true})
	fmt.Fprintln(c.Err, "header")
	at := c.Err.(*busyOutput).show("body\n", "2", nil)
	c.composer().tick()
	if got := strings.Join(term.screen(), "\n"); at != nil || c.composer().replace(passage{from: at, to: at}) || !strings.HasPrefix(got, "header\nbody\n───") {
		t.Fatal(at, got)
	}
}
