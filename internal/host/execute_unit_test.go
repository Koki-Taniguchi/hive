package host

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type scriptedTurn struct {
	Turns
	send func(context.Context, usecase.Submit, agent.Hooks) (usecase.Outcome, error)
}

func (s scriptedTurn) Send(ctx context.Context, q usecase.Submit, h agent.Hooks) (usecase.Outcome, error) {
	return s.send(ctx, q, h)
}

type activeThread struct {
	Threads
	key string
}

func (p activeThread) Status(_ context.Context, id, server string) (usecase.ThreadStatus, error) {
	return usecase.ThreadStatus{Thread: domain.Thread{ID: id, Active: p.key}, Waiting: 3}, nil
}

func TestSendBindsAfterStartAndReleasesOnEveryExit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{{"success", nil}, {"error", domain.ErrConflict}} {
		t.Run(tc.name, func(t *testing.T) {
			q := initial("request")
			q.Submit.Thread = "conversation"
			effect := domain.Effect{Thread: "conversation", Key: "request"}
			var l *Local
			var run context.Context
			var handle runHandle
			var events []string
			outcome := usecase.Outcome{Turn: domain.Turn{Key: "request", Status: domain.Completed}}
			port := scriptedTurn{send: func(ctx context.Context, req usecase.Submit, h agent.Hooks) (usecase.Outcome, error) {
				run = ctx
				if req != q.Submit || ctx.Err() != nil || h.Details {
					t.Fatal(req, ctx.Err(), h.Details)
				}
				if n, _ := l.Activity(); n != 0 {
					t.Fatal("registered before admission")
				}
				h.Started(req.Thread, req.Key)
				handle = l.handle(effect)
				if handle.done == nil || handle.stream == nil || handle.stopping != ctx.Done() {
					t.Fatal("incorrect lifetime")
				}
				h.Text("first")
				h.Text("second")
				if s, _, _ := handle.stream.snapshot(); s != "firstsecond" {
					t.Fatal(s)
				}
				h.Activity(activity.Reconnecting("lost"))
				if v := handle.stream.notices[0]; v == nil || v.Output != "lost" {
					t.Fatal("followers miss the reconnect notice", v)
				}
				return outcome, tc.failure
			}}
			l = New(Services{Turns: port})
			v, err := l.Call(t.Context(), q, Events{
				Started: func(id, key string) {
					if n, w := l.Activity(); n != 1 || w != 0 {
						t.Fatal(n, w)
					}
					events = append(events, id+"/"+key)
				},
				Text: func(text string) { events = append(events, text) },
			})
			if !errors.Is(err, tc.failure) || !slices.Equal(events, []string{"conversation/request", "first", "second"}) {
				t.Fatal(err, events)
			}
			if tc.failure == nil {
				if v.Outcome == nil || v.Outcome.Turn.Key != outcome.Turn.Key {
					t.Fatal(v.Outcome)
				}
			} else if v.Outcome != nil {
				t.Fatal("leaked partial outcome")
			}
			if n, w := l.Activity(); n != 0 || w != 0 || !errors.Is(run.Err(), context.Canceled) {
				t.Fatal(n, w, run.Err())
			}
			select {
			case <-handle.done:
			default:
				t.Fatal("readers still waiting")
			}
		})
	}
}

func TestStopCancelsOnlyTheAddressedRunAndBlocksNewSteering(t *testing.T) {
	l := New(Services{})
	e := domain.Effect{Thread: "thread", Key: "run"}
	stop := func(id, key string) error {
		_, err := l.Call(t.Context(), Request{Op: Stop, Thread: id, Key: key}, Events{})
		return err
	}
	_, err := l.execute(t.Context(), Events{}, func(ctx context.Context, h agent.Hooks) (usecase.Outcome, error) {
		h.Started(e.Thread, e.Key)
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
		for _, q := range []domain.Effect{{Thread: e.Thread, Key: "old"}, {Thread: "other", Key: e.Key}} {
			if err := stop(q.Thread, q.Key); !errors.Is(err, domain.ErrStale) || ctx.Err() != nil || l.sender(e, false) == nil {
				t.Fatal(err, ctx.Err())
			}
		}
		if err := stop(e.Thread, e.Key); err != nil || ctx.Err() != context.Canceled || l.sender(e, true) != nil {
			t.Fatal(err, ctx.Err())
		}
		return usecase.Outcome{}, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(stop(e.Thread, e.Key), domain.ErrStale) {
		t.Fatal(err)
	}
}

func TestStatusDuringQuestionAndApproval(t *testing.T) {
	l := New(Services{Threads: activeThread{key: "run"}})
	check := func(reason string, canSteer bool, running, finished int) {
		t.Helper()
		v, err := l.Call(t.Context(), Request{Op: Status, Thread: "one"}, Events{})
		s := v.Status
		if err != nil || s == nil || s.Thread.ID != "one" || s.Waiting != 3 || s.CanSteer != canSteer || s.WaitingFor != reason ||
			s.RunningTools != running || s.FinishedTools != finished {
			t.Fatal(s, err)
		}
	}
	var run context.Context
	var events []activity.Event
	owner := Events{
		Activity: func(e activity.Event) { events = append(events, e) },
		Details:  true,
		Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
			if ctx != run || a.Action != "write" {
				t.Fatal(a)
			}
			check("approval", false, 1, 0)
			return agent.Decision{Allow: true}
		},
		Input: func(ctx context.Context, q agent.Question) []string {
			if ctx != run || q.Text != "where?" {
				t.Fatal(q)
			}
			check("input", false, 0, 1)
			return []string{"here"}
		},
	}
	_, err := l.execute(t.Context(), owner, func(ctx context.Context, h agent.Hooks) (usecase.Outcome, error) {
		run = ctx
		h.Started("one", "run")
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
		check("", true, 0, 0)
		h.Activity(activity.Event{Item: activity.Item{Number: 1, State: activity.Running}})
		h.Activity(activity.Event{Delta: true, Item: activity.Item{Number: 2, State: activity.Running}, Input: "partial"})
		if !h.Details || !h.Confirm(agent.Approval{Action: "write"}).Allow {
			t.Fatal("owner decision lost")
		}
		check("", true, 1, 0)
		h.Activity(activity.Event{Item: activity.Item{Number: 1, State: activity.Completed}})
		if !slices.Equal(h.Input(agent.Question{Text: "where?"}), []string{"here"}) {
			t.Fatal("answer lost")
		}
		check("", true, 0, 1)
		return usecase.Outcome{}, nil
	})
	if err != nil || len(events) != 3 || events[1].Input != "partial" {
		t.Fatal(events, err)
	}
	check("", false, 0, 0)
}

func TestNoObserverCannotApproveOrAnswer(t *testing.T) {
	l := New(Services{})
	_, err := l.execute(t.Context(), Events{Details: true}, func(_ context.Context, h agent.Hooks) (usecase.Outcome, error) {
		h.Started("thread", "run")
		h.Text("no owner")
		if h.Details || h.Confirm(agent.Approval{}) != (agent.Decision{}) || h.Input(agent.Question{}) != nil {
			t.Fatal("missing observer received a grant")
		}
		return usecase.Outcome{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
