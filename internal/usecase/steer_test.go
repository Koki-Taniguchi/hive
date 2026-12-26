package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestSteeringIsJournaledBeforeDeliveryAndIncludedInHandoff(t *testing.T) {
	fixture := newStore(t)
	ctx := t.Context()
	var next, prior agent.Request
	deliveries := 0
	var s *usecase.Service
	var saved agent.SteerFunc
	statuses := []agent.Delivery{agent.Accepted, agent.Queued, agent.Rejected, "unexpected"}
	run := func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if q.Key != "root" {
			next = q
			return agent.Result{}, nil
		}
		prior = q
		h.Steering(func(call context.Context, key, body string) (agent.Delivery, error) {
			// Re-enter from a different transaction while the provider runs.
			v, err := s.Show(call, "root")
			if err != nil || len(v.Turns) != 1 || len(v.Turns[0].Steers) != deliveries+1 {
				t.Fatal(v, err)
			}
			item := &v.Turns[0].Steers[deliveries]
			if item.Delivery != agent.Pending || item.Key != key || item.Text != body || item.At.IsZero() {
				t.Fatal(item)
			}
			item.Text = "aliased"
			if d, err := s.PriorSteer(call, "root", "root", key, body); err != nil || d != agent.Pending {
				t.Fatal(d, err)
			}
			if _, err := saved(call, key, body); err != usecase.ErrSteerBusy {
				t.Fatal("concurrent steering not guarded", err)
			}
			status := statuses[deliveries]
			deliveries++
			return status, nil
		})
		return agent.Result{Session: "session-A", Text: "answer"}, nil
	}
	s = open(t, fixture, run)
	result, err := s.Send(ctx, first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
		saved = send
		if _, err := send(ctx, "bad key", "body"); err == nil {
			t.Fatal("accepted invalid key")
		}
		if _, err := send(ctx, "valid", " "); err == nil {
			t.Fatal("accepted blank instruction")
		}
		for i, want := range []agent.Delivery{agent.Accepted, agent.Queued, agent.Rejected, agent.Unknown} {
			key, text := fmt.Sprintf("s%d", i), fmt.Sprintf("extra-%d", i)
			for range 2 {
				if got, err := send(ctx, key, text); err != nil || got != want {
					t.Fatal(i, got, err)
				}
			}
			if _, err := send(ctx, key, text+"new"); err != domain.ErrConflict {
				t.Fatal(err)
			}
		}
	}})
	if err != nil || deliveries != 4 || result.Turn.Prompt != prior.Prompt || len(result.Turn.Steers) != 4 {
		t.Fatal(result, err, deliveries)
	}
	if _, err := saved(ctx, "late", "stale"); err != domain.ErrStale {
		t.Fatal(err)
	}
	result.Turn.Steers[0].Text = "corrupt"
	reopened := open(t, fixture, run)
	if got, err := reopened.PriorSteer(ctx, "root", "root", "s0", "extra-0"); err != nil || got != agent.Accepted {
		t.Fatal(got, err)
	}
	for _, args := range [][3]string{{"root", "root", "unknown"}, {"wrong", "root", "s0"}, {"root", "missing", "s0"}} {
		if _, err := reopened.PriorSteer(ctx, args[0], args[1], args[2], "extra-0"); err != domain.ErrStale {
			t.Fatal(args, err)
		}
	}
	if _, err := inject(s, "turn", 1).PriorSteer(ctx, "root", "root", "s0", "extra-0"); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	c := follow("next")
	c.Provider = "b"
	send(t, reopened, c)
	if !strings.Contains(next.Context, "extra-0") || !strings.Contains(next.Context, "extra-1") ||
		strings.Contains(next.Context, "extra-2") || strings.Contains(next.Context, "extra-3") || strings.Contains(next.Context, "corrupt") {
		t.Fatal(next.Context)
	}
}

func TestSteerFailureAndRecovery(t *testing.T) {
	for _, mode := range []string{"before", "after", "crash"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			calls := 0
			s := open(t, newStore(t), func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
				h.Steering(func(context.Context, string, string) (agent.Delivery, error) {
					calls++
					if mode == "crash" {
						panic("simulate lost process")
					}
					return agent.Accepted, nil
				})
				return agent.Result{}, nil
			})
			run := s
			if mode == "before" {
				run = inject(s, "saveTurn", 2)
			} else if mode == "after" {
				run = inject(s, "saveTurn", 3)
			}
			func() {
				defer func() {
					v := recover()
					if mode == "crash" && v != "simulate lost process" || mode != "crash" && v != nil {
						t.Fatal(v)
					}
				}()
				_, err := run.Send(ctx, first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
					d, err := send(ctx, "instruction", "additional")
					if !errors.Is(err, errStorage) || mode == "after" && d != agent.Unknown {
						t.Fatal(d, err)
					}
				}})
				if err != nil {
					t.Fatal(err)
				}
			}()
			if err := s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			view, err := s.Show(ctx, "root")
			if err != nil || len(view.Turns) != 1 {
				t.Fatal(view, err)
			}
			turn := view.Turns[0]
			if mode == "before" {
				if calls != 0 || len(turn.Steers) != 0 {
					t.Fatal(calls, turn)
				}
			} else if calls != 1 || len(turn.Steers) != 1 || turn.Steers[0].Delivery != agent.Unknown {
				t.Fatal(calls, turn)
			}
		})
	}
}

func TestSteerRejectsTheKeyOfARun(t *testing.T) {
	var s *usecase.Service
	s = open(t, newStore(t), func(_ context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Steering != nil {
			h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
		}
		return agent.Result{Text: "done"}, nil
	})
	send(t, s, first("root"))
	_, err := s.Send(t.Context(), follow("next"), agent.Hooks{Steering: func(steer agent.SteerFunc) {
		if steer == nil {
			return
		}
		if _, err := s.Enqueue(t.Context(), follow("waiting"), "S"); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]error{"root": domain.ErrConflict, "waiting": domain.ErrConflict, "new": nil} {
			if _, err := steer(t.Context(), key, "again"); err != want {
				t.Errorf("%s: %v", key, err)
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSteerLimitsArePerTurn(t *testing.T) {
	s := open(t, newStore(t), func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
		return agent.Result{}, nil
	})
	for _, tc := range []struct {
		key   string
		count int
		text  string
	}{{"count", 32, "one"}, {"bytes", 2, strings.Repeat("🐝", 65536)}} {
		_, err := s.Send(t.Context(), first(tc.key), agent.Hooks{Steering: func(send agent.SteerFunc) {
			for i := range tc.count {
				if _, err := send(t.Context(), fmt.Sprint(i), tc.text); err != nil {
					t.Fatal(tc.key, i, err)
				}
			}
			if _, err := send(t.Context(), "overflow", "x"); err != usecase.ErrSteerLimit {
				t.Fatal(tc.key, err)
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestLostAcknowledgementNeverSendsTheSameInstructionTwice(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	calls := 0
	lost := errors.New("driver stopped without delivery status")
	s := open(t, fixture, func(_ context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) {
			calls++
			return "", lost
		})
		return agent.Result{}, nil
	})
	out, err := s.Send(ctx, first("root"), agent.Hooks{Steering: func(deliver agent.SteerFunc) {
		if v, e := deliver(ctx, "instruction", "only once"); v != agent.Unknown || !errors.Is(e, lost) {
			t.Fatal(v, e)
		}
		if v, e := deliver(ctx, "instruction", "only once"); v != agent.Unknown || e != nil {
			t.Fatal(v, e)
		}
	}})
	if err != nil || calls != 1 || len(out.Turn.Steers) != 1 || out.Turn.Steers[0].Delivery != agent.Unknown {
		t.Fatal(calls, err, out)
	}
	after := open(t, fixture, nil)
	if v, e := after.PriorSteer(ctx, "root", "root", "instruction", "only once"); e != nil || v != agent.Unknown {
		t.Fatal(v, e)
	}
}
