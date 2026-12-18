package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestCallSeparatesInteractiveAndMachineEvents(t *testing.T) {
	for _, op := range []host.Op{host.Send, host.Enqueue, host.Steer} {
		t.Run(string(op), func(t *testing.T) {
			for mask := range 32 {
				verbose, detach, plan, machine, tty := mask&1 != 0, mask&2 != 0, mask&4 != 0, mask&8 != 0, mask&16 != 0
				var hooks *host.Events
				if tty {
					hooks = &host.Events{Confirm: func(context.Context, agent.Approval) agent.Decision { return agent.Decision{} }, Input: func(context.Context, agent.Question) []string { return nil }}
				}
				called := 0
				api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
					called++
					details := !machine && verbose && op == host.Send && !detach
					delegate := tty && !machine && op == host.Send && !detach && !plan
					if h.Details != details || q.Submit.Delegate != delegate || (h.Confirm != nil) != (tty && !machine) || (h.Input != nil) != (tty && !machine) || (h.Text != nil) == machine || (h.Started != nil) == machine || (h.Activity != nil) == machine {
						t.Fatal(mask, q, h)
					}
					return host.Response{}, context.Canceled
				})
				c := Client{API: api, Verbose: verbose}
				_, err := c.call(t.Context(), host.Request{Op: op, Detach: detach, Submit: usecase.Submit{Plan: plan, Text: "request @claude"}}, machine, hooks)
				if called != 1 || !errors.Is(err, context.Canceled) {
					t.Fatal(mask, called, err)
				}
			}
		})
	}
}

func TestStreamEndsOnItsOwnLineEvenWhenInterrupted(t *testing.T) {
	for _, tc := range []struct{ stream, want string }{
		{"", ""}, {"a", "a\n"}, {"b\n", "b\n"}, {"\nc", "\nc\n"}, {"\x1b]", "�]\n"},
	} {
		var out, logs strings.Builder
		api := fakeAPI(func(_ context.Context, _ host.Request, h host.Events) (host.Response, error) {
			if h.Text == nil || h.Started == nil || h.Activity != nil {
				t.Fatal(h)
			}
			h.Started("thread\nlabel", "key\tvalue")
			h.Text(tc.stream)
			return host.Response{}, context.Canceled
		})
		c := Client{API: api, Activity: "none", Out: &out, Err: &logs}
		if _, err := c.call(t.Context(), host.Request{Op: host.Send}, false, nil); !errors.Is(err, context.Canceled) || out.String() != tc.want || logs.String() != "[thread\\nlabel] started  request=key\\tvalue\n" {
			t.Fatalf("output %q log %q err %v", out.String(), logs.String(), err)
		}
	}
}

func TestCallPrintsLiveOrRecordedActivityExactlyOnce(t *testing.T) {
	for _, live := range []bool{false, true} {
		for _, limited := range []bool{false, true} {
			turn := displayedTurn()
			item := activity.Item{Number: 1, Kind: activity.Search, State: activity.Failed}
			turn.Reply.Activity = activity.Log{Items: []activity.Item{item}, Limited: limited}
			api := fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
				if live {
					h.Activity(activity.Event{Item: item})
				}
				return answerFor(q, turn), nil
			})
			n, out, logs := client(t, api, "", false, "thread", "start", "ask")
			if n != 0 || out != "途中\n回答\n" || strings.Count(logs, "#1 Search  failed") != 1 || strings.Contains(logs, "作業 1 件") || strings.Contains(logs, "first 256") != limited {
				t.Fatal(n, live, limited, out, logs)
			}
		}
	}
}

func TestIncompleteRepliesCannotAdvanceTheDialogue(t *testing.T) {
	for _, op := range []host.Op{host.Send, host.Follow, host.Status, host.Steer, host.Enqueue, host.Queue, host.Notes, host.Show, host.Context} {
		t.Run(string(op), func(t *testing.T) {
			c := Client{API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) { return host.Response{}, nil })}
			q := host.Request{Op: op, Thread: "here", Key: "run", Project: testProject, Submit: usecase.Submit{Thread: "here", Key: "message"}}
			for _, machine := range []bool{false, true} {
				if _, err := c.call(t.Context(), q, machine, nil); !errors.Is(err, usecase.ErrChanged) {
					t.Fatal(err)
				}
			}
		})
	}
	if responseMatches(host.Request{Op: host.Status, Thread: "current"}, host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: "other"}}}) {
		t.Fatal("unexpected thread")
	}
	turn := displayedTurn()
	if responseMatches(host.Request{Op: host.Send}, host.Response{Outcome: &usecase.Outcome{}}) {
		t.Fatal("missing status")
	}
	for _, op := range []host.Op{host.Follow, host.Send} {
		q := host.Request{Op: op, Thread: turn.At.Thread, Key: turn.Key}
		r := host.Response{Accepted: &domain.Effect{Thread: q.Thread, Key: q.Key}, Outcome: &usecase.Outcome{Turn: turn}}
		if responseMatches(q, r) {
			t.Fatal("ambiguous outcome", op)
		}
	}
}

func TestOnlyAnExactReplayMayReturnARunningReceipt(t *testing.T) {
	for _, thread := range []string{"", "existing"} {
		q := host.Request{Op: host.Send, Submit: usecase.Submit{Thread: thread, Key: "key"}}
		id := thread
		if id == "" {
			id = "key"
		}
		turn := displayedTurn()
		turn.At.Thread, turn.Key = id, "key"
		for _, status := range []domain.Status{domain.Running, domain.Completed, "invalid"} {
			turn.Status = status
			for _, replay := range []bool{false, true} {
				r := host.Response{Outcome: &usecase.Outcome{Turn: turn, Replayed: replay}}
				accepted := status == domain.Completed || replay && status == domain.Running
				if responseMatches(q, r) != accepted {
					t.Fatal(q, status, replay)
				}
				follow := host.Request{Op: host.Follow, Thread: id, Key: "key"}
				if responseMatches(follow, r) != (status == domain.Completed) {
					t.Fatal("follow", status, replay)
				}
				r.Outcome.Turn.At.Thread = "other"
				if responseMatches(q, r) {
					t.Fatal("accepted another thread", q)
				}
				r.Outcome.Turn.At.Thread, r.Outcome.Turn.Key = id, "other"
				if responseMatches(q, r) {
					t.Fatal("accepted another key", q)
				}
			}
		}
	}
}
