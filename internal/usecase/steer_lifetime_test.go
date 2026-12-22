package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestPriorSteerDistinguishesUnknownDeliveryAndStaleRequest(t *testing.T) {
	s := idleService(t)
	turn := domain.Turn{At: policy.Anchor{Thread: "root"}, Key: "run", Status: domain.Running,
		Steers: []domain.Steer{{Key: "done", Text: "body", Delivery: agent.Accepted}}}
	for _, tc := range []struct {
		name, key, text string
		want            error
	}{
		{"not_ready", "new", "ask", usecase.ErrSteerUnavailable},
		{"changed", "done", "different", domain.ErrConflict},
		{"missing", "done", "body", domain.ErrStale},
		{"other_thread", "done", "body", domain.ErrStale},
		{"other_run", "done", "body", domain.ErrStale},
		{"finished", "new", "ask", domain.ErrStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := turnSnapshot{Conversation: s.Conversation, turn: turn, found: tc.name != "missing"}
			switch tc.name {
			case "other_thread":
				src.turn.At.Thread = "other"
			case "other_run":
				src.turn.Key = "other"
			case "finished":
				src.turn.Status = domain.Completed
			}
			svc := *s
			svc.Conversation = src
			got, err := svc.PriorSteer(t.Context(), "root", "run", tc.key, tc.text)
			if !errors.Is(err, tc.want) || got != "" {
				t.Fatal(got, err)
			}
		})
	}
}

func TestProviderExitCancelsPendingSteeringBeforeFinishing(t *testing.T) {
	synctest.Test(t, providerExitCancelsPendingSteering)
}

func providerExitCancelsPendingSteering(t *testing.T) {
	ctx := t.Context()
	// Only a failure waits for this deadline. A normal exit must cancel
	// delivery while the steering client and host are both still connected.
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pending := make(chan struct{})
	delivered := make(chan error, 1)
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(c context.Context, _, _ string) (agent.Delivery, error) {
			close(pending)
			<-c.Done()
			return agent.Unknown, c.Err()
		})
		select {
		case <-pending:
			return agent.Result{Text: "finished"}, nil
		case err := <-delivered:
			return agent.Result{}, fmt.Errorf("steering completed before provider exit: %v", err)
		case <-call.Done():
			return agent.Result{}, call.Err()
		}
	})
	v, err := s.Send(ctx, first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
		go func() {
			_, err := send(call, "ask", "extra")
			delivered <- err
		}()
	}})
	if err != nil || v.Turn.Status != domain.Completed || len(v.Turn.Steers) != 1 || v.Turn.Steers[0].Delivery != agent.Unknown {
		t.Fatal(v, err)
	}
	if err := <-delivered; !errors.Is(err, context.Canceled) {
		t.Fatal("pending delivery survived the provider", err)
	}
	if got, err := s.PriorSteer(ctx, "root", "root", "ask", "extra"); got != agent.Unknown || err != nil {
		t.Fatal(got, err)
	}
}

func TestSteeringAndProviderFailuresStaySeparate(t *testing.T) {
	failed := errors.New("provider stopped")
	lost := errors.New("acknowledgement unavailable")
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return "invalid", lost })
		return agent.Result{}, failed
	})
	var late agent.SteerFunc
	ctx := t.Context()
	v, err := s.Send(ctx, first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
		late = send
		if status, err := send(ctx, "ask", "hello"); status != agent.Unknown || !errors.Is(err, lost) {
			t.Fatal(status, err)
		}
	}})
	if err != nil || v.Turn.Status != domain.Failed || v.Turn.Failure != failed.Error() {
		t.Fatal(v, err)
	}
	if _, err := late(ctx, "ask", "hello"); !errors.Is(err, domain.ErrStale) {
		t.Fatal(err)
	}
}

func TestCancelledRunStopsSteeringBeforeProviderReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := open(t, newStore(t), func(live context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Steering(func(context.Context, string, string) (agent.Delivery, error) {
			t.Fatal("cancelled run accepted an instruction")
			return "", nil
		})
		return agent.Result{}, live.Err()
	})
	out, err := s.Send(ctx, first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
		cancel() // The caller outlives the run. The stored turn is still running.
		if got, err := send(t.Context(), "extra", "text"); got != "" || !errors.Is(err, domain.ErrStale) {
			t.Fatal(got, err)
		}
	}})
	if err != nil || out.Turn.Status != domain.Interrupted || len(out.Turn.Steers) != 0 {
		t.Fatal(out, err)
	}
}

func TestSteeringTimeoutBelongsOnlyToOneInstruction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := open(t, newStore(t), func(live context.Context, _ agent.Request, h agent.Hooks) (agent.Result, error) {
			h.Steering(func(call context.Context, key, _ string) (agent.Delivery, error) {
				if key == "slow" {
					<-call.Done()
					return agent.Unknown, call.Err()
				}
				return agent.Accepted, call.Err()
			})
			return agent.Result{}, live.Err()
		})
		out, err := s.Send(t.Context(), first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
			before := time.Now()
			got, err := send(t.Context(), "slow", "first")
			if got != agent.Unknown || !errors.Is(err, context.DeadlineExceeded) || time.Since(before) != 20*time.Second {
				t.Fatal(got, err, time.Since(before))
			}
			if got, err := send(t.Context(), "next", "second"); got != agent.Accepted || err != nil {
				t.Fatal(got, err)
			}
		}})
		if err != nil || out.Turn.Status != domain.Completed || len(out.Turn.Steers) != 2 ||
			out.Turn.Steers[0].Delivery != agent.Unknown || out.Turn.Steers[1].Delivery != agent.Accepted {
			t.Fatal(out, err)
		}
	})
}

func TestAbsentSteeringReceiverIsNotAdvertisedToDriver(t *testing.T) {
	s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Steering != nil {
			t.Fatal("driver sees unavailable steering channel")
		}
		return agent.Result{}, nil
	})
	send(t, s, first("root"))
}

func TestLostConnectionKeepsTheTurnRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runs, withdrawn := 0, 0
		s := open(t, newStore(t), func(_ context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			runs++
			if runs == 1 {
				h.Steering(func(context.Context, string, string) (agent.Delivery, error) { return agent.Accepted, nil })
				return agent.Result{}, agent.ErrConnectionLost
			}
			if !strings.Contains(r.Prompt, "working:\nextra") {
				t.Error("lost the steering text", r.Prompt)
			}
			return agent.Result{Text: "done"}, nil
		})
		v, err := s.Send(t.Context(), first("root"), agent.Hooks{Steering: func(send agent.SteerFunc) {
			if send == nil {
				withdrawn++
			} else if _, err := send(t.Context(), "ask", "extra"); err != nil {
				t.Error(err)
			}
		}})
		if err != nil || runs != 2 || withdrawn != 1 || v.Turn.Status != domain.Completed || v.Turn.Reply.Text != "done" {
			t.Fatalf("%+v %v %d", v.Turn, err, runs)
		}
	})
}
