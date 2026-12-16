package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/usecase"
)

func TestUsageRetainsLastQuotaByProfile(t *testing.T) {
	ctx := t.Context()
	var tick int64
	count := int64(37)
	calls := 0
	s := open(t, t.TempDir(), func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		calls++
		out := agent.Result{Usage: agent.Usage{SessionTokens: &count}}
		if r.Key == "a" {
			out.Usage.Limits = []agent.Quota{{Name: "weekly", UsedPercent: 60}}
		}
		return out, nil
	})
	s.Now = func() time.Time { tick++; return time.Unix(tick, 0) }
	original := send(t, s, first("a"))
	count = 99
	send(t, s, first("b"))
	send(t, s, usecase.Submit{Thread: "a", Provider: "b", Text: "hi", Key: "c"})
	v, err := s.Usage(ctx, "")
	if err != nil || len(v) != 2 {
		t.Fatal(v, err)
	}
	if v[0].Thread != "b" || v[0].Key != "b" || *v[0].Usage.SessionTokens != 99 || !v[0].LimitsAt.Equal(original.Turn.Ended) || len(v[0].Usage.Limits) != 1 || v[0].Usage.Limits[0].UsedPercent != 60 || len(v[1].Usage.Limits) != 0 {
		t.Fatal(v)
	}
	scoped, err := s.Usage(ctx, "a")
	if err != nil || len(scoped) != 2 || *scoped[0].Usage.SessionTokens != 37 {
		t.Fatal(scoped, err)
	}
	if _, err := s.Usage(ctx, "unknown"); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("usage started a provider: %d calls", calls)
	}
}
