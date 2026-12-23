//go:build !hiveunit

package host

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestReadOnlyFollowersDontBlockOwnerOrControlIt(t *testing.T) {
	synctest.Test(t, concurrentReaders)
}

func concurrentReaders(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	l, ctx := serviceHost(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		h.Write("一")
		close(started)
		select {
		case <-run.Done():
			return agent.Result{}, run.Err()
		case <-finish:
		}
		if h.Ask(q.Key, "only owner", "no follower may approve") {
			t.Error("approved")
		}
		h.Write("二")
		return agent.Result{Text: "一二", Session: "private"}, nil
	})
	owner := make(chan error, 1)
	var output strings.Builder
	go func() {
		_, err := l.Call(ctx, initial("live"), Events{Text: func(text string) { output.WriteString(text) }})
		owner <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	q := Request{Op: Follow, Thread: "live", Key: "live"}
	pending := callHost(t, ctx, l, Request{Op: Context, Thread: q.Thread})
	if pending.Pending == nil || pending.Pending.Prompt != "start" || pending.Pending.GrantHash != "" || len(pending.Timeline.Turns) != 0 {
		t.Fatal(pending)
	}
	for _, bad := range []Request{{Op: Follow, Thread: "another", Key: "live"}, {Op: Follow, Thread: "live", Key: "another"}} {
		if _, err := l.Call(ctx, bad, Events{}); !errors.Is(err, domain.ErrStale) {
			t.Fatal(bad, err)
		}
	}
	if _, err := New(l.s).Call(ctx, q, Events{}); err == nil || !strings.Contains(err.Error(), "attach") {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.Call(canceled, q, Events{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	const n = 8
	ready, release := make(chan struct{}, n), make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			var text strings.Builder
			v, err := l.Call(ctx, q, Events{Text: func(s string) {
				if text.Len() == 0 {
					if s != "一" {
						t.Error("wrong prefix", s)
					}
					ready <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				text.WriteString(s)
			}, Confirm: func(context.Context, agent.Approval) agent.Decision {
				t.Error("approval forwarded")
				return agent.Decision{Allow: true}
			}})
			if err != nil || v.Outcome == nil || v.Outcome.Turn.Reply.Text != text.String() || text.String() != "一二" || v.Outcome.Turn.Reply.Session != "" {
				t.Error(v, err, text.String())
			}
		})
	}
	for range n {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(finish)
	select {
	case err := <-owner:
		if err != nil || output.String() != "一二" {
			t.Fatal(err, output.String())
		}
	case <-ctx.Done():
		t.Fatal("a reader blocked the provider")
	}
	close(release)
	wg.Wait()
	result := callHost(t, ctx, l, q)
	if result.Outcome.Turn.Status != domain.Completed || result.Outcome.Replayed || callHost(t, ctx, l, Request{Op: Context, Thread: q.Thread}).Pending != nil {
		t.Fatal(result)
	}
}
