package host

import (
	"context"
	"fmt"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type previousSteer struct {
	Turns
	lookups [][4]string
}

func (s *previousSteer) PriorSteer(_ context.Context, thread, run, key, text string) (agent.Delivery, error) {
	s.lookups = append(s.lookups, [4]string{thread, run, key, text})
	return agent.Accepted, nil
}

func TestSteerWithoutChannelCannotReserveSender(t *testing.T) {
	e := domain.Effect{Thread: "t", Key: "run"}
	l := New(Services{})
	if l.sender(e, true) != nil || len(l.running) != 0 {
		t.Fatal("invented a run")
	}
	l.running[e] = runHandle{}
	if l.sender(e, true) != nil || l.running[e].sending {
		t.Fatal("reserved an absent sender")
	}
}

func TestStaleSteerChannelChecksReceiptExactlyOnce(t *testing.T) {
	e := domain.Effect{Thread: "t", Key: "run"}
	turns := &previousSteer{}
	l := New(Services{Turns: turns})
	attempts := 0
	l.running[e] = runHandle{steer: func(context.Context, string, string) (agent.Delivery, error) {
		attempts++
		return "", fmt.Errorf("driver stopped: %w", domain.ErrStale)
	}}
	q := Request{Op: Steer, Key: e.Key, Submit: usecase.Submit{Thread: e.Thread, Key: "id", Text: "message"}}
	reply, err := l.Call(t.Context(), q, Events{})
	if err != nil || attempts != 1 || l.running[e].sending || reply.Steered == nil || reply.Steered.Delivery != agent.Accepted {
		t.Fatal(reply, err, attempts)
	}
	if len(turns.lookups) != 1 || turns.lookups[0] != [4]string{"t", "run", "id", "message"} {
		t.Fatal(turns.lookups)
	}
}

func TestSteeringReservesTheChannelUntilTheDriverReplies(t *testing.T) {
	turns := &previousSteer{}
	l := New(Services{Turns: turns})
	e := domain.Effect{Thread: "thread", Key: "run"}
	req := Request{Op: Steer, Key: e.Key, Submit: usecase.Submit{Thread: e.Thread, Key: "note", Text: "extra"}}
	calls := 0
	l.running[e] = runHandle{steer: func(ctx context.Context, key, text string) (agent.Delivery, error) {
		calls++
		if calls != 1 || key != "note" || text != "extra" || l.sender(e, false) != nil {
			t.Fatal("steering was not exclusive", calls, key, text)
		}
		// A retry from another client can consult the receipt even while
		// the first client is still waiting for the driver.
		r, err := l.Call(ctx, req, Events{})
		if err != nil || r.Steered == nil || r.Steered.Delivery != agent.Accepted {
			t.Fatal(r, err)
		}
		return agent.Queued, nil
	}}
	r, err := l.Call(t.Context(), req, Events{})
	want := SteerResult{Thread: e.Thread, Run: e.Key, Key: "note", Delivery: agent.Queued}
	if err != nil || r.Steered == nil || *r.Steered != want || calls != 1 || l.sender(e, false) == nil {
		t.Fatal(r, err, calls)
	}
	if len(turns.lookups) != 1 || turns.lookups[0] != [4]string{"thread", "run", "note", "extra"} {
		t.Fatal(turns.lookups)
	}
}
