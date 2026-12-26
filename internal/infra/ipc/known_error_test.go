package ipc

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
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
}
