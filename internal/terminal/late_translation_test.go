package terminal

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// lateSession runs whole turns and the input box between them on one screen.
type lateSession struct {
	t         *testing.T
	term      *testTerminal
	client    Client
	selection *selectionScreen
	editor    *lineinput.Editor
	calls     chan translationCall
	turnErr   error
}

func startLateSession(t *testing.T, rows int) *lateSession {
	term := newTestTerminal(60, rows)
	c, selection := recordedOn(term)
	selection.height = func() int { return rows }
	c.Settings = japaneseSettings
	c.late = &lateTranslations{changed: make(chan struct{}, 1)}
	s := &lateSession{t: t, term: term, client: c, selection: selection, calls: make(chan translationCall, 16)}
	s.editor = &lineinput.Editor{Reader: lineinput.New(strings.NewReader(""), io.Discard), Raw: selection.enable, Out: c.Out, Width: c.Width, ANSI: true, Chrome: true,
		OnEvent: selection.handle, AboveChanged: c.late.changed, Above: func() func() { return c.late.above(c.Out.(*selectionWriter)) }}
	return s
}

func (s *lateSession) screen() string {
	time.Sleep(2 * translationRetry)
	synctest.Wait()
	s.term.answer(s.selection)
	time.Sleep(2 * translationRetry)
	synctest.Wait()
	return strings.Join(s.term.screen(), "\n")
}

func (s *lateSession) turn(run func(host.Events)) {
	c := s.client.withComposer(s.editor)
	c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Translate {
			call := translationCall{*q.Value, make(chan string)}
			s.calls <- call
			text, err := call.reply(ctx)
			return host.Response{Translation: &usecase.Translation{Text: text}}, err
		}
		s.screen()
		run(h)
		return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{At: policy.Anchor{Thread: "t"}, Key: "k", Status: domain.Completed}}}, s.turnErr
	})
	ev, stop := c.startBusyQueue(s.t.Context(), scriptedLines(""), host.Events{}, nil)
	q := host.Request{Op: host.Send, Submit: usecase.Submit{Project: "/p", Thread: "t", Key: "k", Provider: "claude", Model: "opus", Text: "go"}}
	if _, err := c.call(s.t.Context(), q, false, &ev); err != nil && s.turnErr == nil {
		s.t.Error(err)
	}
	stop()
}

// idle shows the input box while f runs.
func (s *lateSession) idle(f func()) {
	in, keys := io.Pipe()
	s.editor.Reader = lineinput.New(in, io.Discard)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.editor.Edit(s.t.Context(), "> ")
	}()
	s.screen()
	f()
	keys.Close()
	<-done
}

func TestTranslationContinuesAfterTheTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startLateSession(t, 40)
		s.turn(func(h host.Events) {
			h.Thinking("Why.\n\n")
			h.Text("The first answer.\n")
		})
		var first translationCall
		s.idle(func() {
			first = <-s.calls
			if got := s.screen(); !strings.Contains(got, "│ Why.\n") || s.client.late.empty() {
				t.Error(got)
			}
		})
		// The next turn may finish first, and it moves with the rows above it.
		s.turn(func(h host.Events) {
			h.Thinking("Then.\n\n")
			h.Text("The second answer.\n")
			second := <-s.calls
			first.answer <- "理由は、\n二つです。"
			if got := s.screen(); !strings.Contains(got, "│ 理由は、\n  │ 二つです。\n") || !strings.Contains(got, "│ Then.\n") {
				t.Error("during the next turn\n" + got)
			}
			first = second
		})
		s.idle(func() {
			first.answer <- "次に。"
			got := s.screen()
			inOrder(t, got, "│ 理由は、\n  │ 二つです。\n", "The first answer.", "│ 次に。\n", "The second answer.", "────")
			if strings.Contains(got, "Then.") || strings.Count(got, "次に。") != 1 || !strings.Contains(got, ">") || !s.client.late.empty() {
				t.Error(got)
			}
		})
	})
}

func TestLateTranslationOfOffScreenText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startLateSession(t, 12)
		s.turn(func(h host.Events) {
			h.Thinking("Why.\n\n")
			h.Text(strings.Repeat("row\n\n", 12))
		})
		s.idle(func() {
			before := s.screen()
			(<-s.calls).answer <- "理由。"
			if got := s.screen(); got != before || !s.client.late.empty() {
				t.Errorf("%s\nwant\n%s", got, before)
			}
			if all := scrolledBack(s.selection, s.term); strings.Contains(all, "Why.") || !strings.Contains(all, "│ 理由。\n") {
				t.Error(all)
			}
		})
	})
}

func TestLateTranslationsStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startLateSession(t, 40)
		think := func(h host.Events) { h.Thinking("Why.\n\n") }
		s.turn(think)
		s.client.late.stop() // waits for the call
		s.turnErr = io.EOF
		s.turn(think)
		if !s.client.late.empty() {
			t.Error("still running")
		}
	})
}

func TestLateTranslationWaitsForTheScrollView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startLateSession(t, 14)
		s.turn(func(h host.Events) {
			h.Text("one\n\ntwo\n\nthree\n\nfour\n\n")
			h.Thinking("Why.\n\n")
		})
		s.idle(func() {
			s.selection.handle(lineinput.Key{Kind: lineinput.KeyMouse, Button: 64})
			(<-s.calls).answer <- "理由。"
			if got := s.screen(); strings.Contains(got, "理由。") {
				t.Error(got)
			}
			s.selection.handle(lineinput.Key{Kind: lineinput.KeyEscape})
			if got := s.screen(); !strings.Contains(got, "│ 理由。\n") {
				t.Error(got)
			}
		})
	})
}
