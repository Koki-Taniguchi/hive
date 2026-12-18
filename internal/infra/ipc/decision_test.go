package ipc

import (
	"context"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestRefusalMessageIsScopedToCurrentRequest(t *testing.T) {
	ctx, r := setup(t, func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		for _, kind := range []string{"feedback", "ordinary", "conflicting"} {
			a := agent.Approval{Run: q.Key, Action: kind, Feedback: kind != "ordinary"}
			d := h.Review(a)
			if d.Allow || kind == "feedback" && d.Message != "別の方法で" || kind != "feedback" && d.Message != "" {
				t.Error(a, d)
			}
		}
		return agent.Result{}, nil
	})
	count := 0
	_, err := r.Call(ctx, start("owner"), host.Events{Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
		count++
		return agent.Decision{Message: "別の方法で", Allow: a.Action == "conflicting"}
	}})
	if err != nil || count != 3 {
		t.Fatal(count, err)
	}
}
