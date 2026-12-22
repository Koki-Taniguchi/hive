package terminal

import (
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// A local call and a reply from the background server have the same
// invariants. An incomplete reply must not advance the dialogue or print
// a successful JSON null result.
func responseMatches(q host.Request, r host.Response) bool {
	if r.Outcome != nil && q.Op != host.Send && q.Op != host.Follow ||
		r.Accepted != nil && q.Op != host.Send ||
		r.Steered != nil && q.Op != host.Steer ||
		r.Enqueued != nil && q.Op != host.Enqueue {
		return false
	}
	switch q.Op {
	case host.Models:
		return matchesModels(q.Provider, r.Models)
	case host.Send:
		if r.Accepted != nil {
			return q.Detach && r.Outcome == nil && q.MatchesStart(*r.Accepted)
		}
		return sendResult(r.Outcome, q.Submit.ThreadID(), q.Submit.Key) && slices.Equal(r.Outcome.Turn.Files, q.Submit.Files.References())
	case host.Follow:
		return r.Outcome != nil && r.Outcome.Turn.MatchesRequest(q.Thread, q.Key) && r.Outcome.Turn.Status.Finished()
	case host.Steer:
		v := r.Steered
		return v != nil && q.Key != "" && v.Run == q.Key && matchesChange(q.Submit, v.Thread, v.Key)
	case host.Enqueue:
		v := r.Enqueued
		return v != nil && matchesChange(q.Submit, v.Thread, v.Key)
	case host.Status:
		return r.Status != nil && q.Thread != "" && r.Status.Thread.ID == q.Thread
	case host.Queue:
		if r.Queue == nil || q.Thread == "" || r.Queue.Thread != q.Thread {
			return false
		}
		for _, item := range r.Queue.Items {
			if item.Key == "" || item.Thread != q.Thread {
				return false
			}
		}
		return true
	case host.Show, host.Context:
		if r.Timeline == nil || q.Thread == "" || r.Timeline.Thread.ID != q.Thread {
			return false
		}
		return r.Pending == nil || q.Op == host.Context && matchesPending(r.Timeline.Thread, *r.Pending)
	case host.Usage:
		return matchesUsage(q, r)
	case host.Notes:
		return r.Memory != nil && q.Project != "" && r.Memory.Project == q.Project
	default:
		return true
	}
}

func matchesUsage(q host.Request, r host.Response) bool {
	if q.Period != "" {
		return r.Report != nil && r.Report.Period == q.Period && r.Report.GroupBy == q.GroupBy && len(r.Usage) == 0
	}
	if r.Report != nil {
		return false
	}
	provider := policy.CanonicalProvider(q.Provider)
	for _, row := range r.Usage {
		if q.Thread != "" && row.Thread != q.Thread || provider != "" && row.Target.Provider != provider {
			return false
		}
	}
	return true
}

// A duplicate request returns its original receipt without waiting for the
// owner. Running is valid only for a replay of that exact request. Follow,
// by contrast, waits for a terminal result.
func sendResult(v *usecase.Outcome, thread, key string) bool {
	if v == nil || !v.Turn.MatchesRequest(thread, key) {
		return false
	}
	return v.Turn.Status.Finished() || (v.Replayed && v.Turn.Status == domain.Running)
}

// Both changes refer to an existing conversation. Steer has a third
// identity, the run receiving the additional instruction.
func matchesChange(s usecase.Submit, thread, key string) bool {
	return thread != "" && key != "" && thread == s.Thread && key == s.Key
}

func matchesPending(th domain.Thread, p domain.Turn) bool {
	return th.OwnsTurn(p) && (p.Status == domain.Running || p.Status.Finished())
}
