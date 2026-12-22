package host

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestActivityDetailRequiresAnOptedInObserver(t *testing.T) {
	input := activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: activity.Running}, Input: "cmd", Output: "out", Truncated: true}
	for _, details := range []bool{false, true} {
		var got []activity.Event
		h := Events{Details: details, Activity: func(e activity.Event) { got = append(got, e) }}
		h.Report(input)
		h.Report(activity.Event{Output: "delta", Delta: true})
		if details {
			if len(got) != 2 || got[0] != input || !got[1].Delta || got[1].Output != "delta" {
				t.Fatal(got)
			}
		} else if len(got) != 1 || got[0] != (activity.Event{Item: input.Item}) {
			t.Fatal(got)
		}
	}
	(Events{}).Report(input)
	var delGot []activity.Event
	dh := Events{Activity: func(e activity.Event) { delGot = append(delGot, e) }}
	dh.Report(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Running}, Input: "claude/opus · task"})
	dh.Report(activity.Event{Parent: 10001, Agent: "claude/opus", Item: activity.Item{Number: 10001001, Kind: activity.Read, State: activity.Running}, Input: "secret"})
	if len(delGot) != 2 || delGot[0].Input != "claude/opus · task" || delGot[1].Parent != 10001 || delGot[1].Agent != "claude/opus" || delGot[1].Input != "" {
		t.Fatalf("delegate filter = %+v", delGot)
	}
	notice := activity.Reconnecting("Connection lost")
	if dh.Report(notice); len(delGot) != 3 || delGot[2] != notice {
		t.Fatalf("lost the reconnect notice: %+v", delGot)
	}
}

func TestOnlyNonemptyStreamChangesWakeReaders(t *testing.T) {
	var s stream
	_, _, wake := s.snapshot()
	s.append("")
	select {
	case <-wake:
		t.Fatal("empty output woke readers")
	default:
	}
	s.record(activity.Item{Number: 1, State: activity.Completed})
	select {
	case <-wake:
	default:
		t.Fatal("no wake on tool completion")
	}
	_, _, next := s.snapshot()
	if next == wake {
		t.Fatal("new readers subscribed to an expired notification")
	}
	select {
	case <-next:
		t.Fatal("new notification already fired")
	default:
	}
}

func TestStreamFitsExactlyOneMiB(t *testing.T) {
	var s stream
	s.append(strings.Repeat("x", (1<<20)-1))
	s.append("!")
	s.append("excess")
	body, _, _ := s.snapshot()
	if len(body) != 1<<20 || !strings.HasSuffix(body, "!") {
		t.Fatal(len(body))
	}
}

func TestProgressCountsUseOnlyValidCallNumbers(t *testing.T) {
	var s stream
	for _, number := range []int{-1, 0, 1, activity.MaxCalls, activity.MaxCalls + 1} {
		s.record(activity.Item{Number: number, State: activity.Running})
	}
	s.record(activity.Item{Number: 1, State: activity.Completed})
	if run, finished := s.counts(); run != 1 || finished != 1 {
		t.Fatal(run, finished)
	}
}

func TestMarkersNeverEmitEmptyText(t *testing.T) {
	var s stream
	s.record(activity.Item{Number: 1, State: activity.Running})
	s.append("answer")
	s.record(activity.Item{Number: 1, State: activity.Completed})
	done := make(chan struct{})
	close(done)
	var chunks []string
	err := s.read(t.Context(), done, Events{Text: func(text string) { chunks = append(chunks, text) }})
	if err != nil || len(chunks) != 1 || chunks[0] != "answer" {
		t.Fatal(chunks, err)
	}
}

func TestCanceledReaderReceivesNoBufferedOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var s stream
	s.append("already buffered")
	err := s.read(ctx, make(chan struct{}), Events{Text: func(string) { t.Fatal("canceled client received output") }})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestFinalFlushReportsCancellationInsideCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var s stream
		done, result := make(chan struct{}), make(chan error, 1)
		var text string
		s.append("partial")
		go func() {
			result <- s.read(ctx, done, Events{Text: func(v string) {
				text += v
				if v == "final" {
					stop()
				}
			}})
		}()
		synctest.Wait()
		if text != "partial" {
			t.Fatal(text)
		}
		// Finish wins the race with a final pending wake. Publish both the
		// bytes and the close while holding the writer's lock.
		s.mu.Lock()
		s.body.WriteString("final")
		close(done)
		s.mu.Unlock()
		if err := <-result; !errors.Is(err, context.Canceled) || text != "partialfinal" {
			t.Fatal(err, text)
		}
	})
}

func TestFollowingACanceledStreamNeverReadsStorage(t *testing.T) {
	for _, early := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			l := New(Services{})
			e := domain.Effect{Thread: "thread", Key: "key"}
			l.running[e] = runHandle{stream: &stream{}, done: make(chan struct{})}
			result := make(chan error, 1)
			if early {
				cancel()
			}
			go func() { _, err := l.follow(ctx, e, Events{}); result <- err }()
			synctest.Wait()
			cancel()
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestLiveDetailsDoNotBecomeReplayMarkers(t *testing.T) {
	l := New(Services{})
	for _, h := range []Events{{Details: true}, {Activity: func(activity.Event) {}}, {Activity: func(activity.Event) {}, Details: true}} {
		_, err := l.execute(t.Context(), h, func(_ context.Context, hooks agent.Hooks) (usecase.Outcome, error) {
			if hooks.Details != (h.Details && h.Activity != nil) {
				t.Fatal("details granted without explicit listener")
			}
			hooks.Started("one", "two")
			hooks.Text("text")
			hooks.Activity(activity.Event{Item: activity.Item{Number: 7, State: activity.Running}})
			hooks.Activity(activity.Event{Output: "secret", Delta: true})
			stream := l.handle(domain.Effect{Thread: "one", Key: "two"}).stream
			text, markers, _ := stream.snapshot()
			if text != "text" || len(markers) != 1 || markers[0].item.Number != 7 {
				t.Fatal(text, markers)
			}
			return usecase.Outcome{}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestLateCallbacksNeverRestoreAnExpiredRun(t *testing.T) {
	l := New(Services{})
	effect := domain.Effect{Thread: "id", Key: "run"}
	var late agent.Hooks
	_, err := l.execute(t.Context(), Events{Input: func(context.Context, agent.Question) []string { return nil }}, func(_ context.Context, h agent.Hooks) (usecase.Outcome, error) {
		h.Started(effect.Thread, effect.Key)
		late = h
		return usecase.Outcome{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	late.Steering(nil)
	late.Input(agent.Question{})
	l.releaseSender(effect, false)
	if n, _ := l.Activity(); n != 0 {
		t.Fatal("late delivery revived the completed run")
	}
}

func TestStreamBoundAndCancellation(t *testing.T) {
	var s stream
	s.append("")
	s.append("ok")
	s.append(strings.Repeat("x", maxStream-1))
	s.append("no suffix")
	if body, _, _ := s.snapshot(); body != "ok" {
		t.Fatal(len(body))
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := s.read(ctx, nil, Events{Text: func(string) { cancel() }}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	close(closed)
	if err := s.read(t.Context(), closed, Events{}); err != nil {
		t.Fatal(err)
	}
}

func TestStreamPreservesPrefixAndOrderProperty(t *testing.T) {
	check := func(items []uint16, cut uint8) bool {
		var s stream
		var got, want strings.Builder
		at := min(int(cut)%32, len(items))
		add := func(items []uint16) {
			for _, v := range items {
				text := string(rune(v))
				want.WriteString(text)
				s.append(text)
			}
		}
		add(items[:at])
		first, _, wake := s.snapshot()
		done := make(chan struct{})
		go func() { add(items[at:]); close(done) }()
		if err := s.read(t.Context(), done, Events{Text: func(v string) { got.WriteString(v) }}); err != nil {
			return false
		}
		select {
		case <-wake:
			if at == len(items) {
				return false
			}
		default:
			if at != len(items) {
				return false
			}
		}
		return got.String() == want.String() && strings.HasPrefix(got.String(), first) && len([]rune(first)) == at
	}
	testprop.Config{Cases: 500}.Check(t, check)
}

func TestOnlySummariesReachFollowers(t *testing.T) {
	var s stream
	s.append("one")
	for n := 1; n <= activity.MaxCalls; n++ {
		s.record(activity.Item{Number: n, Kind: activity.Command, State: activity.Running})
		s.record(activity.Item{Number: n, Kind: activity.Command, State: activity.Completed, ExitCode: new(0)})
	}
	s.record(activity.Item{Number: 1, Kind: activity.Command, State: activity.Running})
	s.append("two")
	if a, b := s.counts(); a != 0 || b != activity.MaxCalls {
		t.Fatal(a, b)
	}
	done := make(chan struct{})
	close(done)
	for range 2 {
		count := 0
		var got string
		if err := s.read(t.Context(), done, Events{Details: true, Activity: func(e activity.Event) {
			if got != "one" || e.Item.Number != 1+count/2 {
				t.Fatal(got, count, e)
			}
			if count%2 != 0 {
				if *e.Item.ExitCode != 0 {
					t.Fatal("shared code")
				}
				*e.Item.ExitCode = 10
			}
			count++
		}, Text: func(s string) { got += s }}); err != nil || got != "onetwo" || count != 2*activity.MaxCalls {
			t.Fatal(err, got, count)
		}
	}
}

func TestFollowersSeeTheCurrentReconnectNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s stream
		s.append("text")
		s.notify(activity.Reconnecting("Retry 1"))
		s.notify(activity.Reconnecting("Retry 2"))
		child := activity.Reconnecting("Child")
		child.Parent = 10001
		s.notify(child)
		var got []string
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- s.read(ctx, nil, Events{
				Text:     func(v string) { got = append(got, v) },
				Activity: func(e activity.Event) { got = append(got, e.Output) },
			})
		}()
		synctest.Wait()
		s.append("more")
		synctest.Wait()
		s.notify(activity.Reconnecting(""))
		synctest.Wait()
		cancel()
		<-done
		if strings.Join(got, "|") != "text|Retry 2|Child|more|" {
			t.Fatalf("%q", got)
		}
	})
}
