package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// asked is one question that waits for its answer.
type asked struct {
	host.Request
	host.Events
	ctx    context.Context
	answer chan string // closed for a failure
}

func (a asked) call(n int, state activity.State, tool, input string) {
	a.Activity(activity.Event{Item: activity.Item{Number: n, Kind: activity.Read, State: state}, Tool: tool, Input: input})
}

// typedKeys blocks a reader until the next key, as a terminal does.
type typedKeys struct {
	mu    sync.Mutex
	typed *sync.Cond
	buf   []byte
}

func (k *typedKeys) Read(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for len(k.buf) == 0 {
		k.typed.Wait()
	}
	n := copy(p, k.buf)
	k.buf = k.buf[n:]
	return n, nil
}

func (k *typedKeys) write(keys string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.buf = append(k.buf, keys...)
	k.typed.Broadcast()
}

func (k *typedKeys) waiting() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.buf) > 0
}

// cardBench shows the composer of a running turn on a small screen.
type cardBench struct {
	*testing.T
	term   *testTerminal
	client Client // without the composer
	turned Client // with the composer of the turn
	in     *typedKeys
	reader *lineinput.Reader
	side   *asides
	ctrl   busyQueueControl
	events host.Events
	asked  chan asked
	copied []string
}

func newCardBench(t *testing.T, cols, rows int) *cardBench {
	b := &cardBench{T: t, term: newTestTerminal(cols, rows), side: newAsides(), asked: make(chan asked, 4)}
	b.side.cards = true
	b.in = new(typedKeys)
	b.in.typed = sync.NewCond(&b.in.mu)
	b.reader = lineinput.New(b.in, io.Discard)
	b.client = Client{ANSI: true, Out: b.term, Err: b.term, HasInput: b.in.waiting,
		Width: func() int { return b.term.cols }, Height: func() int { return len(b.term.cells) },
		Raw: func() (func(), error) { return func() {}, nil }, CopySelection: func(s string) { b.copied = append(b.copied, s) },
		API: fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Ask {
				t.Errorf("unexpected %s", q.Op)
			}
			call := asked{q, h, ctx, make(chan string)}
			b.asked <- call
			select {
			case text, ok := <-call.answer:
				if !ok {
					return host.Response{}, errors.New("offline")
				}
				return host.Response{Aside: &usecase.Aside{Target: policy.Target{Provider: "claude", Model: "opus"}, Text: text}}, nil
			case <-ctx.Done():
				return host.Response{}, ctx.Err()
			}
		})}
	return b
}

func (b *cardBench) composer() Client {
	return b.client.withComposer(&lineinput.Editor{Reader: b.reader, Raw: b.client.Raw, Out: b.client.Out, ANSI: true, Chrome: true})
}

// turn starts the input of a turn of the thread.
func (b *cardBench) turn(thread string, base host.Events) *cardBench {
	b.turned = b.composer()
	b.events, b.ctrl = b.turned.startBusyQueueWithOptions(b.Context(), b.reader, base, nil, busyQueueOptions{thread: thread, asides: b.side})
	b.settle()
	return b
}

func (b *cardBench) settle() {
	time.Sleep(4 * busyPollInterval)
	synctest.Wait()
}

func (b *cardBench) press(keys string) {
	b.in.write(keys)
	b.settle()
}

func (b *cardBench) ask(question string) asked {
	b.Helper()
	b.press("/btw " + question + "\r")
	return b.next()
}

// next returns a question that was just sent.
func (b *cardBench) next() asked {
	b.Helper()
	select {
	case a := <-b.asked:
		return a
	default:
		b.Fatalf("no question was sent:\n%s", b.screen())
		panic("unreachable")
	}
}

func (b *cardBench) reply(a asked, text string) {
	a.answer <- text
	b.settle()
}

func (b *cardBench) screen() string {
	return strings.TrimRight(strings.Join(b.term.screen(), "\n"), "\n")
}

// shows checks the whole visible text without the rules around the title.
func (b *cardBench) shows(want ...string) {
	b.Helper()
	var got []string
	for _, row := range b.term.screen() {
		if row != "" && strings.Trim(row, "─") != "" {
			got = append(got, row)
		}
	}
	if !slices.Equal(got, want) {
		b.Fatalf("screen:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func onCard(t *testing.T, cols, rows int, run func(t *testing.T, b *cardBench)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		b := newCardBench(t, cols, rows)
		run(t, b)
		if b.ctrl.stop != nil {
			b.ctrl.stop()
		}
		b.side.close()
	})
}

func TestCardFollowsTheAnswer(t *testing.T) {
	onCard(t, 60, 24, func(t *testing.T, b *cardBench) {
		b.turn("th", host.Events{})
		b.press("draft")
		before := b.screen()
		b.press("\x15")
		q := b.ask("how far?")
		if q.Submit.Thread != "th" || q.Submit.Text != "how far?" || len(q.Earlier) != 0 {
			t.Fatalf("%+v", q.Request)
		}
		b.shows("? btw how far?", "  Answering… 0s", "Esc cancel")

		q.Text("Let me look.")
		q.call(1, activity.Running, "Read", "/p/a.go")
		b.settle()
		b.shows("? btw how far?", "  ● Read(/p/a.go)", "  Answering… 0s", "Esc cancel")
		q.call(1, activity.Completed, "Read", "")
		q.call(2, activity.Failed, "Grep", "x")
		q.Text("Half")
		q.Text(" **way**")
		b.settle()
		b.shows("? btw how far?", "  ✓ Read(/p/a.go)", "  ✗ Grep(x)", "  Half way", "  Answering… 0s", "Esc cancel")
		time.Sleep(3 * time.Second)
		b.settle()
		if got := b.screen(); !strings.Contains(got, "Answering… 3s") {
			t.Fatal(got)
		}

		// The turn prints on while the card is open.
		fmt.Fprintln(b.turned.Out, "from the turn")
		b.reply(q, "Half **way**, done")
		b.shows("from the turn", "? btw how far?", "  Tools: 1 Read, 1 Grep", "  Half way, done", "  claude/opus · 3s", "Esc close · c copy · f ask in chat")
		b.press("\x1b")
		b.press("draft")
		if got := b.screen(); got != "from the turn\n"+before {
			t.Fatalf("a trace is left:\n%s\nwant:\n%s", got, before)
		}
	})
}

func numbered(n int) string {
	var rows []string
	for i := range n {
		rows = append(rows, fmt.Sprintf("- row %d", i+1))
	}
	return strings.Join(rows, "\n")
}

func TestCardScrolls(t *testing.T) {
	onCard(t, 70, 24, func(t *testing.T, b *cardBench) {
		b.turn("th", host.Events{})
		b.reply(b.ask("list"), numbered(30))
		at := func(step, first, last string) {
			t.Helper()
			got := b.screen()
			if !strings.Contains(got, "scroll "+first+"-"+last+"/30") || !strings.Contains(got, "row "+first+"\n") || !strings.Contains(got, "row "+last+"\n") || !strings.Contains(got, "? btw list") {
				t.Fatalf("%s: want %s-%s\n%s", step, first, last, got)
			}
		}
		at("open", "1", "11")
		b.press("\x1b[A")
		at("above the start", "1", "11")
		b.press("\x1b[B\x1b[B")
		at("down", "3", "13")
		b.press("\x1b[6~")
		at("page down", "14", "24")
		b.press("\x1b[6~")
		at("past the end", "20", "30")
		b.press("\x1b[A")
		at("up", "19", "29")
		b.press("\x1b[5~")
		at("page up", "8", "18")

		b.press("\x1b")
		b.press("/btw\r")
		at("reopened", "1", "11")
	})
}

func TestCardFitsASmallScreen(t *testing.T) {
	for _, size := range [][2]int{{30, 10}, {20, 8}, {12, 7}} {
		onCard(t, size[0], size[1], func(t *testing.T, b *cardBench) {
			b.turn("th", host.Events{})
			b.press("/btw a question that is longer than a row of it\r")
			b.reply(b.next(), numbered(30)+"\n\n日本語の長い文章がここに続きます。日本語の長い文章がここに続きます。")
			got := b.screen()
			if !strings.Contains(got, "? btw") || !strings.Contains(got, "row 1") || !strings.Contains(got, "Esc") {
				t.Fatalf("%v\n%s", size, got)
			}
			b.press("\x1b")
			b.press("x")
			if got := b.screen(); strings.Contains(got, "btw") || strings.Contains(got, "row") || !strings.Contains(got, "> x") {
				t.Fatalf("%v: a trace is left\n%s", size, got)
			}
		})
	}
}

func TestCardKeysWhileAnswering(t *testing.T) {
	onCard(t, 60, 24, func(t *testing.T, b *cardBench) {
		b.turn("th", host.Events{})
		q := b.ask("why?")
		b.press("cf and the rest\r") // typed ahead, or a second line of the question
		b.press("\x1b[200~f\x1b\r\x1b[201~")
		b.shows("? btw why?", "  Answering… 0s", "Esc cancel")
		b.press("\x03")
		if q.ctx.Err() == nil || b.side.pending() {
			t.Fatal("the question still runs")
		}
		select {
		case <-b.turned.composer().interrupt:
			t.Fatal("Ctrl+C reached the turn")
		default:
		}
		// A dropped question cannot be opened again.
		b.press("/btw\r")
		if got := b.screen(); !strings.Contains(got, "/btw <question>") || strings.Contains(got, "why?") {
			t.Fatal(got)
		}
		if queued := b.ctrl.stop(); len(queued) != 0 || len(b.copied) != 0 {
			t.Fatal(queued, b.copied)
		}
	})
}

func TestCardCopiesTheAnswer(t *testing.T) {
	onCard(t, 60, 24, func(t *testing.T, b *cardBench) {
		b.turn("th", host.Events{})
		b.reply(b.ask("why?"), "**because**")
		b.press("\x1b[200~c\x1b[201~")
		if len(b.copied) != 0 {
			t.Fatal("copied by a paste", b.copied)
		}
		b.press("c")
		if got := b.screen(); !slices.Equal(b.copied, []string{"**because**"}) || !strings.Contains(got, "copied") {
			t.Fatal(b.copied, got)
		}
		b.press("\x1b[A")
		if got := b.screen(); strings.Contains(got, "copied") || !strings.Contains(got, "c copy") {
			t.Fatal(got)
		}
		b.press("\r")
		if b.side.isOpen() {
			t.Fatal("Enter left the card open")
		}

		q := b.ask("again?")
		close(q.answer)
		b.settle()
		b.press("c")
		if got := b.screen(); len(b.copied) != 1 || !strings.Contains(got, "offline") || strings.Contains(got, "copy") {
			t.Fatal(b.copied, got)
		}
	})
}

func TestCardStepsThroughAnswers(t *testing.T) {
	onCard(t, 70, 24, func(t *testing.T, b *cardBench) {
		b.turn("other", host.Events{})
		b.reply(b.ask("elsewhere?"), "there")
		b.press("\x1b")
		b.ctrl.stop()

		b.turn("th", host.Events{})
		b.reply(b.ask("one?"), "first")
		b.press("\x1b")
		q := b.ask("broken?")
		close(q.answer)
		b.settle()
		b.press("\x1b")
		q = b.ask("two?")
		if want := []usecase.AsideExchange{{Question: "one?", Answer: "first"}}; !slices.Equal(q.Earlier, want) {
			t.Fatal(q.Earlier)
		}
		b.press("\x1b[D") // would hide the running question
		if got := b.screen(); !strings.Contains(got, "? btw two?") {
			t.Fatal(got)
		}
		b.reply(q, "second")
		for _, step := range []struct{ key, question, place string }{
			{"", "two?", "3/3"}, {"\x1b[C", "two?", "3/3"}, {"\x1b[D", "broken?", "2/3"}, {"\x1b[D", "one?", "1/3"}, {"\x1b[D", "one?", "1/3"}, {"\x1b[C", "broken?", "2/3"},
		} {
			b.press(step.key)
			if got := b.screen(); !strings.Contains(got, "? btw "+step.question) || !strings.Contains(got, "←→ "+step.place) {
				t.Fatalf("%+v\n%s", step, got)
			}
		}
		b.press("\x1b")
		b.press("/btw\r")
		if got := b.screen(); !strings.Contains(got, "? btw two?") || !strings.Contains(got, "second") || len(b.asked) != 0 {
			t.Fatal(got)
		}
	})
}

func TestCardSendsOnlyTheEndOfLongAnswers(t *testing.T) {
	onCard(t, 70, 24, func(t *testing.T, b *cardBench) {
		b.turn("th", host.Events{})
		for range 12 {
			b.reply(b.ask("long?"), strings.Repeat("a", 5000)+" end")
			b.press("\x1b")
		}
		q := b.ask("short?")
		if len(q.Earlier) != 10 || len(q.Earlier[0].Answer) > 3000 || !strings.HasSuffix(q.Earlier[0].Answer, "a end") {
			t.Fatal(len(q.Earlier), len(q.Earlier[0].Answer))
		}
	})
}

func TestCardExplainsAnOldServer(t *testing.T) {
	onCard(t, 100, 24, func(t *testing.T, b *cardBench) {
		b.client.API = fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			return host.Response{}, errors.New("unknown operation")
		})
		b.turn("th", host.Events{})
		b.press("/btw why?\r")
		if got := b.screen(); !strings.Contains(got, "too old for /btw") {
			t.Fatal(got)
		}
	})
}

func TestCardFollowsTheWidth(t *testing.T) {
	onCard(t, 60, 24, func(t *testing.T, b *cardBench) {
		resize := make(chan struct{}, 1)
		b.client.Resize = resize
		b.turn("th", host.Events{})
		b.reply(b.ask("why?"), strings.Repeat("word ", 20))
		width := 60
		b.turned.composer().mu.Lock()
		b.turned.composer().width = func() int { return width }
		b.turned.composer().mu.Unlock()
		width = 40
		resize <- struct{}{}
		b.settle()
		for _, row := range b.term.screen() {
			if len([]rune(row)) > 60 || strings.Contains(row, "word") && len(row) > 40 {
				t.Fatalf("%q\n%s", row, b.screen())
			}
		}
	})
}

// cardSession runs whole turns, which end on request.
type cardSession struct {
	*cardBench
	mu     sync.Mutex
	sent   []string
	events host.Events // of the running turn
	finish chan struct{}
	done   chan error
}

func startCardSession(t *testing.T) *cardSession {
	s := &cardSession{cardBench: newCardBench(t, 70, 24), finish: make(chan struct{}), done: make(chan error, 1)}
	side := s.client.API
	s.client.Interactive = true
	s.client.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Ask:
			return side.Call(ctx, q, h)
		case host.Send:
			s.mu.Lock()
			s.sent, s.events = append(s.sent, q.Submit.Text), h
			s.mu.Unlock()
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			<-s.finish
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "turn done"}}), nil
		}
		return host.Response{}, nil
	})
	go func() {
		s.done <- s.client.repl(t.Context(), launch{dir: testProject, provider: "claude", prompt: "slow"}, s.reader)
	}()
	s.settle()
	return s
}

func (s *cardSession) wantSent(want ...string) {
	s.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.sent, want) {
		s.Fatalf("sent %q, want %q", s.sent, want)
	}
}

func (s *cardSession) end() {
	s.finish <- struct{}{}
	s.settle()
}

func (s *cardSession) quit() {
	s.Helper()
	s.press("/quit\r")
	select {
	case err := <-s.done:
		if err != nil {
			s.Fatal(err)
		}
	default:
		s.Fatalf("the session goes on:\n%s", s.screen())
	}
}

func TestCardOutlivesItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startCardSession(t)
		q := s.ask("how far?")
		q.Text("Hal")
		s.end()
		if got := s.screen(); !strings.Contains(got, "turn done") || !strings.Contains(got, "? btw how far?") || !strings.Contains(got, "Hal") {
			t.Fatal(got)
		}
		q.Text("f way")
		s.reply(q, "Half way")
		if got := s.screen(); !strings.Contains(got, "Half way") || !strings.Contains(got, "Esc close") {
			t.Fatal(got)
		}
		s.press("\x1b")
		if got := s.screen(); strings.Contains(got, "Half way") || !strings.Contains(got, "turn done") {
			t.Fatal(got)
		}
		// The prompt takes the card back between turns.
		s.press("/btw\r")
		if got := s.screen(); !strings.Contains(got, "Half way") {
			t.Fatal(got)
		}
		s.press("\x1b")
		s.wantSent("slow")
		s.quit()
	})
}

func TestCardHandsTheQuestionToTheChat(t *testing.T) {
	for _, question := range []string{"why?", "/compact now?", "!ls prints what?", "//host/share is what?"} {
		synctest.Test(t, func(t *testing.T) {
			s := startCardSession(t)
			s.reply(s.ask(question), "because")
			s.press("f")
			if got := s.screen(); strings.Contains(got, "because") || !strings.Contains(got, "1 queued") {
				t.Fatal(got)
			}
			s.end() // steering is not offered by this server, so it waits for the turn
			s.wantSent("slow", question)
			s.end()

			s.reply(s.ask(question), "idle")
			s.press("f")
			s.wantSent("slow", question, question)
			s.end()
			s.quit()
		})
	}
}

func TestWrapStyled(t *testing.T) {
	const red, off = "\x1b[31m", "\x1b[0m"
	for _, tc := range []struct {
		name, text string
		width      int
		want       []string
	}{
		{"fits", "one two", 7, []string{"one two"}},
		{"empty rows stay", "a\n\nb", 7, []string{"a", "", "b"}},
		{"between words", "one two three", 8, []string{"one two", "three"}},
		{"keeps the indent", "  - one two three", 11, []string{"  - one two", "  three"}},
		{"drops a deep indent", "      one two", 8, []string{"", "one two"}},
		{"only spaces", "    ", 6, []string{""}},
		{"one long word", "abcdefghij", 4, []string{"abcd", "efgh", "ij"}},
		{"wide characters", "日本語です", 4, []string{"日本", "語で", "す"}},
		{"style over a break", "one " + red + "two three" + off + " x", 8, []string{"one " + red + "two" + off, red + "three" + off + " x"}},
		{"style between breaks", "aaaa " + red + "bbbb" + off + " cccc", 4, []string{"aaaa", red + "bbbb" + off, "cccc"}},
		{"no cursor commands", "a\x1b[2Jb\x1b]0;title\x07c", 9, []string{"abc"}},
	} {
		got := wrapStyled(tc.text, tc.width)
		for i := range got {
			got[i] = strings.TrimRight(got[i], " ")
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// confirm asks for an approval in the running turn and gives time to see it.
func (s *cardSession) confirm(ctx context.Context) chan agent.Decision {
	decided := make(chan agent.Decision, 1)
	go func() { decided <- s.events.Confirm(ctx, agent.Approval{Action: "codex command"}) }()
	s.settle()
	time.Sleep(time.Second)
	return decided
}

// undecided fails when one of the keys was taken as a choice.
func (s *cardSession) undecided(decided chan agent.Decision) {
	s.Helper()
	select {
	case d := <-decided:
		s.Fatalf("decided by a key for the box: %+v", d)
	default:
	}
}

func TestApprovalIgnoresKeysForTheInputBox(t *testing.T) {
	const paste, end = "\x1b[200~", "\x1b[201~"
	for _, tc := range []struct{ name, before, late, keys, release, after string }{
		{"close the card", "/btw why?\r", "", "\r", "", "? btw why?"},
		{"escape the card", "/btw why?\r", "", "\x1b", "", "? btw why?"},
		{"card letters", "/btw why?\r", "", "fcya\x1b[B", "\r", "? btw why?"},
		{"draft", "a draft", "", " ya", "\r", "> a draft"},
		{"draft of a command", "/btw any", "", " danger?", "\r", "> /btw any"},
		{"unread keys", "", "add", "a", "\r", "> add"},
		{"unread keys after the card", "/btw why?\r", "\x1badd", "a", "\r", "> add"},
		{"history search", "\x12", "", "a", "\r", "search"},
		{"paste into the card", "/btw why?\r" + paste + "x", "", "\ra\x1b[B" + end, "\r", "? btw why?"},
		{"paste into the draft", paste + "x", "", "\ra" + end, "\r", "> x"},
		{"paste into the menu", "", "", paste + "a\ry" + end, "", "Type a follow-up"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := startCardSession(t)
				s.press(tc.before)
				s.in.write(tc.late)
				decided := s.confirm(t.Context())
				s.press(tc.keys)
				s.undecided(decided)
				s.press(tc.release)
				s.undecided(decided)
				s.press("n")
				select {
				case d := <-decided:
					if d.Allow {
						t.Fatal(d)
					}
				default:
					t.Fatalf("no decision\n%s", s.screen())
				}
				if got := s.screen(); !strings.Contains(got, tc.after) {
					t.Fatal(got)
				}
				s.press("\x1b") // still closes the card
				s.press("\x15")
				if s.side.isOpen() {
					t.Fatal(s.screen())
				}
				s.end()
				s.quit()
			})
		})
	}
}

// A key that was on its way to the box when the menu opened is not a choice.
func TestApprovalIgnoresKeysPressedAsItOpens(t *testing.T) {
	for _, tc := range []struct {
		keys    string
		release string // ends the line in the box
	}{
		{"y", "\r"},
		{"please say", "\r"},
		{"ok\r", ""},
		{"\x1b[200~a\rb\x1b[201~", "\r"},
		{"\r", "\r"},
		{"\x1b", "\r"},
		{"\x1b[A", "\r"}, // to the last choice
		{"\x1b[B", "\r"}, // to the denial, which the next Enter must not miss
	} {
		t.Run(fmt.Sprintf("%q", tc.keys), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := startCardSession(t)
				decided := make(chan agent.Decision, 1)
				go func() { decided <- s.events.Confirm(t.Context(), agent.Approval{Action: "codex command"}) }()
				synctest.Wait()
				time.Sleep(dialogGrace - time.Millisecond)
				s.press(tc.keys)
				s.undecided(decided)
				if strings.Contains(s.screen(), "Typing is ignored here") != (tc.release != "") {
					t.Error(s.screen())
				}
				s.press(tc.release)
				s.undecided(decided)
				s.press("\r") // the first choice
				select {
				case d := <-decided:
					if !d.Allow {
						t.Error(d)
					}
				default:
					t.Errorf("no decision\n%s", s.screen())
				}
				s.end()
				s.quit()
			})
		})
	}
}

// The rest of a paste into a cancelled menu goes to the box, but neither
// submits a message nor answers the next menu.
func TestCancelledApprovalKeepsThePaste(t *testing.T) {
	const paste, end = "\x1b[200~", "\x1b[201~"
	for _, tc := range []struct{ name, between, late, after string }{
		{"in the box", "one\rtwo" + end, "", "> one"},
		{"in the next menu", "", "\rya" + end, "Type a follow-up"},
		{"in both", "ye", "\rya" + end, "> ye"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := startCardSession(t)
				ctx, cancel := context.WithCancel(t.Context())
				first := s.confirm(ctx)
				s.press(paste + "x")
				cancel()
				s.press(tc.between)
				if d := <-first; d.Allow {
					t.Fatal(d)
				}
				decided := s.confirm(t.Context())
				s.press(tc.late)
				s.undecided(decided)
				s.press("\x03")
				if d := <-decided; d.Allow {
					t.Fatal(d)
				}
				s.settle()
				if got := s.screen(); !strings.Contains(got, tc.after) || strings.Contains(got, "queued") {
					t.Error(got)
				}
				s.press("\x15\x7f\x15")
				s.end()
				s.wantSent("slow")
				s.quit()
			})
		})
	}
}

func TestCardStaysWithItsConversation(t *testing.T) {
	for _, commands := range []string{"/new\rnext\r", "/fork next\r"} {
		cardOfAnotherConversation(t, commands)
	}
}

func cardOfAnotherConversation(t *testing.T, commands string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := startCardSession(t)
		s.press(commands)
		q := s.ask("why?")
		s.end()
		if q.ctx.Err() == nil {
			t.Fatal("the question outlived its conversation on the screen")
		}
		s.press("f")
		if got := s.screen(); strings.Contains(got, "? btw") || !strings.Contains(got, "> f") {
			t.Fatal(got)
		}
		s.press("\x15/btw\r")
		if got := s.screen(); !strings.Contains(got, "/btw <question>") {
			t.Fatal(got)
		}
		s.wantSent("slow", "next")
		s.end()
		s.quit()
	})
}

func TestCardLeavesFurtherKeysToThePrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startCardSession(t)
		q := s.ask("one?")
		s.end()
		s.reply(q, "first")
		s.press("\r/btw two?\r")
		s.reply(s.next(), "second")
		if got := s.screen(); !strings.Contains(got, "second") || !strings.Contains(got, "2/2") {
			t.Fatal(got)
		}
		s.press("\x1bnext\r")
		s.wantSent("slow", "next")
		s.end()
		s.quit()
	})
}

func TestAnswerWithoutRawMode(t *testing.T) {
	for _, early := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newCardBench(t, 70, 24)
			b.client.Raw = func() (func(), error) { return nil, errors.New("no tty") }
			b.client.askAside(t.Context(), b.side, usecase.Submit{Thread: "th", Text: "why?"})
			b.settle()
			q := b.next()
			if early {
				b.reply(q, "because")
			}
			turn := b.composer()
			if got := turn.viewAside(t.Context(), b.reader, b.side); got != nil || b.side.isOpen() {
				t.Fatal(got)
			}
			if !early {
				go func() { q.answer <- "because" }()
			}
			turn.finishAsides(t.Context(), b.side)
			if got := b.screen(); !strings.Contains(got, "? btw why?\nbecause\nbtw · claude/opus") {
				t.Fatal(got)
			}
		})
	}
}

func TestCardTakesTheRowsOfTheStatus(t *testing.T) {
	onCard(t, 40, 10, func(t *testing.T, b *cardBench) {
		row := func(text string) func(int) string { return func(int) string { return text } }
		b.turned = b.client.withComposerChrome(&lineinput.Editor{Reader: b.reader, Raw: b.client.Raw, Out: b.client.Out, ANSI: true, Chrome: true}, row("context"), row("limits"))
		_, b.ctrl = b.turned.startBusyQueueWithOptions(t.Context(), b.reader, host.Events{}, nil, busyQueueOptions{thread: "th", asides: b.side})
		b.turned.composer().setStatus("working")
		b.turned.composer().setWorkerLines([]string{strings.Repeat("worker ", 20)})
		q := b.ask("why?")
		for i := range 5 {
			q.call(i+1, activity.Running, "Read", fmt.Sprint(i+1))
		}
		q.Text(numbered(9))
		b.settle()
		b.shows("? btw why?", "  ● Read(5)", "    • row 1", "  Answering… 0s", "limits", "Esc cancel · ↑↓ scroll 1-1/9")
	})
}
