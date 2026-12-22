package terminal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// asideSession is a session whose turns and side questions end on request.
type asideSession struct {
	*chanLineReader
	log        lockedBuffer
	interrupts chan struct{}
	finish     chan struct{}
	answer     chan string
	done       chan error

	mu        sync.Mutex
	thread    string
	sent      []string
	asked     []usecase.Submit
	cancelled int
}

func startAsideSession(t *testing.T, prompt string) *asideSession {
	s := &asideSession{chanLineReader: newChanLineReader(), interrupts: make(chan struct{}, 1), finish: make(chan struct{}), answer: make(chan string), done: make(chan error, 1)}
	c := Client{Out: &s.log, Err: &s.log, Interrupts: s.interrupts, HasInput: s.hasInput, API: fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			s.mu.Lock()
			s.sent = append(s.sent, q.Submit.Text)
			s.thread = q.Submit.ThreadID()
			s.mu.Unlock()
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			<-s.finish
			return answerFor(q, domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "turn done"}}), nil
		case host.Ask:
			s.mu.Lock()
			s.asked = append(s.asked, q.Submit)
			s.mu.Unlock()
			select {
			case text := <-s.answer:
				return host.Response{Aside: &usecase.Aside{Target: policy.Target{Provider: "claude", Model: "opus"}, Text: text}}, nil
			case <-ctx.Done():
				s.mu.Lock()
				s.cancelled++
				s.mu.Unlock()
				return host.Response{}, ctx.Err()
			}
		case host.Steer, host.Enqueue, host.Stop:
			t.Errorf("unexpected %s", q.Op)
		}
		return host.Response{}, nil
	})}
	go func() {
		s.done <- c.repl(t.Context(), launch{dir: testProject, provider: "claude", prompt: prompt}, s)
	}()
	s.settle()
	return s
}

func (s *asideSession) settle() {
	time.Sleep(3 * busyPollInterval)
	synctest.Wait()
}

func (s *asideSession) typed(line string) {
	s.push(line)
	s.settle()
}

func (s *asideSession) quit(t *testing.T) {
	t.Helper()
	s.push("/quit")
	if err := <-s.done; err != nil {
		t.Fatal(err)
	}
}

func (s *asideSession) want(t *testing.T, sent []string, asked ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var questions []string
	for _, q := range s.asked {
		if q.Thread != s.thread || q.Key == "" {
			t.Errorf("asked %+v in %s", q, s.thread)
		}
		questions = append(questions, q.Text)
	}
	if !slices.Equal(s.sent, sent) || !slices.Equal(questions, asked) {
		t.Fatalf("sent %q asked %q, want %q %q", s.sent, questions, sent, asked)
	}
}

func TestAsideIsAnsweredWhileTheTurnRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startAsideSession(t, "slow")
		s.typed("/btw  how far? ")
		s.typed("/btw")
		if got := s.log.String(); !strings.Contains(got, "  ? btw: how far?\n") || !strings.Contains(got, "/btw <question>\n") || strings.Contains(got, "queued") {
			t.Fatal(got)
		}
		s.answer <- "half way"
		s.settle()
		if got := s.log.String(); !strings.Contains(got, "? btw how far?\nhalf way\nbtw · claude/opus · 0s\n") || strings.Contains(got, "turn done") {
			t.Fatal(got)
		}
		s.finish <- struct{}{}
		s.quit(t)
		s.want(t, []string{"slow"}, "how far?")
		if got := s.log.String(); !strings.Contains(got, "turn done") || strings.Count(got, "half way") != 1 {
			t.Fatal(got)
		}
	})
}

func TestAsideOutlivesItsTurn(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := startAsideSession(t, "slow")
			s.typed("/btw one")
			s.typed("/btw two")
			s.finish <- struct{}{}
			s.settle()
			s.answer <- "first answer"
			s.settle()
			// The other question still runs, but must not hold this answer back.
			if _, after, ok := strings.Cut(s.log.String(), "turn done"); !ok || !strings.Contains(after, "first answer") {
				t.Fatal(s.log.String())
			}
			s.answer <- "second answer"
			s.quit(t)
			s.want(t, []string{"slow"}, "one", "two")
			if got := s.log.String(); strings.Count(got, "first answer") != 1 || !strings.Contains(got, "second answer") {
				t.Fatal(got)
			}
		})
	})
	t.Run("next queued turn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := startAsideSession(t, "slow")
			s.typed("/btw one")
			s.typed("next")
			s.finish <- struct{}{}
			s.settle()
			s.want(t, []string{"slow", "next"}, "one") // the question delays nothing
			s.answer <- "late answer"
			s.settle()
			if got := s.log.String(); !strings.Contains(got, "late answer") {
				t.Fatal(got)
			}
			s.finish <- struct{}{}
			s.quit(t)
		})
	})
	t.Run("interrupted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := startAsideSession(t, "slow")
			s.typed("/btw one")
			s.finish <- struct{}{}
			s.settle()
			s.interrupts <- struct{}{}
			s.settle()
			if got := s.log.String(); s.cancelled != 1 || !strings.Contains(got, "Cancelled /btw.") || strings.Contains(got, "canceled") {
				t.Fatal(s.cancelled, got)
			}
			s.quit(t)
		})
	})
	t.Run("quit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := startAsideSession(t, "slow")
			s.typed("/btw one")
			s.push("/quit")
			s.settle()
			s.finish <- struct{}{}
			if err := <-s.done; err != nil {
				t.Fatal(err)
			}
			if s.cancelled != 1 { // already when the session returns
				t.Fatal("the question outlived the session")
			}
		})
	})
}

func TestAsideBeforeTheTurnIsAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader := newChanLineReader()
		asked := make(chan usecase.Submit, 1)
		c := Client{Err: &lockedBuffer{}, HasInput: reader.hasInput, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			asked <- q.Submit
			return host.Response{Aside: new(usecase.Aside)}, nil
		})}
		_, ctrl := c.startBusyQueueWithOptions(t.Context(), reader, host.Events{}, nil, busyQueueOptions{thread: "existing", asides: newAsides(), budget: 2000})
		reader.push("/btw why?")
		if q := <-asked; q.Thread != "existing" || q.Text != "why?" || q.HistoryBudget != 2000 {
			t.Fatal(q)
		}
		ctrl.stop()
	})
}

func TestMenusDoNotTakeCommandsAsChoices(t *testing.T) {
	for _, tc := range []struct {
		keys        string
		allow, hint bool
	}{
		{"/btw any danger?\rn", false, true},
		{"/btw any danger?\ry", true, true},
		{"/btw\x1b", false, true},
		{"y", true, false},
	} {
		var log lockedBuffer
		c := Client{ANSI: true, Err: &log, Raw: func() (func(), error) { return func() {}, nil }}
		got, always, handled := c.reviewOverlay(t.Context(), lineinput.New(strings.NewReader(tc.keys), &log), agent.Approval{Action: "codex command"})
		if !handled || always || got.Allow != tc.allow || strings.Contains(log.String(), "Typing is ignored here") != tc.hint {
			t.Errorf("%q: %+v %v %v", tc.keys, got, always, handled)
		}
	}
}

func TestApprovalIgnoresAMessageInProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out lockedBuffer
		c := Client{ANSI: true, NoColor: true, Out: &out, Err: &out, HasInput: func() bool { return in.String() != "" }, Width: func() int { return 70 },
			Raw: func() (func(), error) { return func() {}, nil }}
		lr := lineinput.New(&in, &out)
		c = c.withComposer(&lineinput.Editor{Reader: lr, Raw: c.Raw, Out: c.Out, ANSI: true, Chrome: true})
		review := func(ctx context.Context, a agent.Approval) agent.Decision {
			d, always := c.reviewWithSession(ctx, lr, a)
			if always {
				t.Error("a message allowed the tool for the session")
			}
			return d
		}
		ev, ctrl := c.startBusyQueueWithOptions(t.Context(), lr, host.Events{Confirm: review}, nil, busyQueueOptions{})
		in.WriteString("/btw ")
		time.Sleep(3 * busyPollInterval)
		synctest.Wait()
		in.WriteString("any danger?\rn")
		if ev.Confirm(t.Context(), agent.Approval{Action: "codex command"}).Allow {
			t.Fatal("a message allowed the action")
		}
		// The draft is still there afterwards.
		out.Reset()
		in.WriteString("x")
		time.Sleep(3 * busyPollInterval)
		synctest.Wait()
		if got := withoutSGR(out.String()); !strings.Contains(got, "> /btw x") {
			t.Fatalf("%q", got)
		}
		ctrl.stop()
	})
}

func TestIdleAside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := startAsideSession(t, "")
		s.typed("/btw too early")
		if got := s.log.String(); !strings.Contains(got, "No conversation to ask about yet\n") {
			t.Fatal(got)
		}
		s.push("work")
		s.settle()
		s.finish <- struct{}{}
		s.settle()
		s.typed("/btw")
		s.typed("/model codex/gpt-6-luna")
		s.typed("/btw what changed?")
		s.answer <- "nothing"
		s.quit(t)
		s.want(t, []string{"work"}, "what changed?")
		if s.asked[0].Provider != "codex" || s.asked[0].Model != "gpt-6-luna" {
			t.Fatal(s.asked)
		}
		if got := s.log.String(); strings.Count(got, "what changed?") != 1 || !strings.Contains(got, "/btw <question>\n") || !strings.Contains(got, "nothing\n") {
			t.Fatal(got)
		}
	})
}

func TestAsideWaitEndsWithTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log lockedBuffer
		c := Client{Err: &log, API: fakeAPI(func(ctx context.Context, _ host.Request, _ host.Events) (host.Response, error) {
			<-ctx.Done()
			return host.Response{}, ctx.Err()
		})}
		ctx, cancel := context.WithCancel(t.Context())
		side := newAsides()
		if got := c.askAside(ctx, side, usecase.Submit{Thread: "t", Text: "q"}); got != "" {
			t.Fatal(got)
		}
		cancel()
		c.finishAsides(ctx, side)
		if side.pending() {
			t.Fatal("still waiting")
		}
	})
}

func TestAsideInComposer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in, out lockedBuffer
		answer := make(chan string)
		c := Client{ANSI: true, NoColor: true, Out: &out, Err: &out, HasInput: func() bool { return in.String() != "" }, Width: func() int { return 70 },
			Raw: func() (func(), error) { return func() {}, nil },
			API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				if q.Op != host.Ask || q.Submit.Thread != "th-1" || q.Submit.Text != "how far?" {
					t.Errorf("unexpected %+v", q)
				}
				return host.Response{Aside: &usecase.Aside{Text: <-answer}}, nil
			})}
		lr := lineinput.New(&in, &out)
		c = c.withComposer(&lineinput.Editor{Reader: lr, Raw: c.Raw, Out: c.Out, ANSI: true, Chrome: true})
		_, ctrl := c.startBusyQueueWithOptions(t.Context(), lr, host.Events{}, nil, busyQueueOptions{thread: "th-1", run: "run", asides: newAsides()})
		in.WriteString("/btw how far?\rdraft")
		time.Sleep(5 * busyPollInterval)
		synctest.Wait()
		answer <- "half way"
		time.Sleep(3 * busyPollInterval)
		synctest.Wait()
		got := withoutSGR(out.String())
		if !strings.Contains(got, "  ? btw: how far?") || !strings.Contains(got, "half way") || strings.LastIndex(got, "> draft") < strings.Index(got, "half way") {
			t.Fatalf("%q", got)
		}
		if queued := ctrl.stop(); len(queued) != 0 {
			t.Fatal(queued)
		}
	})
}

func TestFormatAside(t *testing.T) {
	tokens := int64(1234)
	answer := &usecase.Aside{Target: policy.Target{Provider: "claude"}, Text: "**yes**\n", Usage: agent.Usage{Model: "opus", Tokens: &tokens}}
	for _, tc := range []struct {
		name string
		v    *usecase.Aside
		err  error
		want string
	}{
		{"answer", answer, nil, "\n? btw why?\n**yes**\nbtw · claude/opus · 5s · 1.2k tokens\n\n"},
		{"failure", nil, errors.New("offline"), "offline"},
		{"old server", nil, errors.New("unknown operation"), "the running hive server is too old for /btw"},
	} {
		if got := (Client{}).formatAside("why?", tc.v, tc.err, 5*time.Second); !strings.Contains(got, tc.want) || strings.Contains(got, "\033") {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	// Without a composer the spinner still owns the current row.
	if got := (Client{ANSI: true}).formatAside("why?", answer, nil, 0); !strings.HasPrefix(got, "\r\033[2K") {
		t.Errorf("%q", got)
	}
}

func TestAsideRejectsAnEmptyResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log lockedBuffer
		interrupts := make(chan struct{}, 1)
		c := Client{Err: &log, Interrupts: interrupts, API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			time.Sleep(time.Second)
			interrupts <- struct{}{} // together with the answer
			return host.Response{}, nil
		})}
		side := newAsides()
		c.askAside(t.Context(), side, usecase.Submit{Thread: "t", Text: "q"})
		c.finishAsides(t.Context(), side)
		if got := log.String(); len(interrupts) != 0 || !strings.Contains(got, usecase.ErrChanged.Error()) && !strings.Contains(got, "Cancelled /btw.") {
			t.Fatal(len(interrupts), got)
		}
	})
}
