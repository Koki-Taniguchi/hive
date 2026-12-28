package ipc

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Automations tell an unknown run or thread from a failed request.
func TestKnownErrorsCrossTheSocket(t *testing.T) {
	ctx, r := setup(t, nil)
	for _, c := range []struct {
		q    host.Request
		want error
	}{
		{host.Request{Op: host.Follow, Thread: "missing", Key: "missing"}, domain.ErrStale},
		{host.Request{Op: host.Status, Thread: "missing"}, domain.ErrMissing},
	} {
		if _, err := r.Call(ctx, c.q, host.Events{}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.q.Op, err, c.want)
		}
	}

	var busy error
	ctx, r = setup(t, func(ctx context.Context, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
		_, busy = r.Call(ctx, host.Request{Op: host.Send, Submit: usecase.Submit{Key: "second", Thread: "first", Text: "hello"}}, host.Events{})
		return agent.Result{Text: "done"}, nil
	})
	if call(t, ctx, r, start("first")); !errors.Is(busy, domain.ErrBusy) {
		t.Error(busy)
	}
}
