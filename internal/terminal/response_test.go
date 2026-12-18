package terminal

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestQueueAndSteerConfirmTheirOwnChange(t *testing.T) {
	for _, op := range []host.Op{host.Enqueue, host.Steer} {
		t.Run(string(op), func(t *testing.T) {
			q := host.Request{Op: op, Key: "run", Submit: usecase.Submit{Thread: "thread", Key: "change"}}
			for _, thread := range []string{"thread", "wrong", ""} {
				for _, key := range []string{"change", "wrong", ""} {
					for _, run := range []string{"run", "wrong", ""} {
						replyTo := host.Request{Key: run, Submit: usecase.Submit{Thread: thread, Key: key}}
						r := queuedFor(replyTo)
						if op == host.Steer {
							r = steeredFor(replyTo)
						}
						want := thread == "thread" && key == "change" && (op == host.Enqueue || run == "run")
						if responseMatches(q, r) != want {
							t.Fatal(thread, key, run, want)
						}
						replyTo.Op = op
						if responseMatches(replyTo, r) != (thread != "" && key != "" && (op != host.Steer || run != "")) {
							t.Fatal("missing identity", thread, key, run)
						}
					}
				}
			}
		})
	}
}

func TestOnlyTheRequestedViewCanBePrinted(t *testing.T) {
	for _, op := range []host.Op{host.Status, host.Queue, host.Show, host.Context, host.Notes} {
		t.Run(string(op), func(t *testing.T) {
			q := host.Request{Op: op, Thread: "thread"}
			if op == host.Notes {
				q.Thread, q.Project = "", "/project"
			}
			for _, id := range []string{"thread", "/project", "other", ""} {
				var r host.Response
				th := domain.Thread{ID: id}
				switch op {
				case host.Status:
					r.Status = &usecase.ThreadStatus{Thread: th}
				case host.Queue:
					r.Queue = &usecase.QueueView{Thread: id}
				case host.Show, host.Context:
					r.Timeline = &usecase.Timeline{Thread: th}
				case host.Notes:
					r.Memory = &domain.Memory{Project: id}
				}
				want := id == "thread" && op != host.Notes || id == "/project" && op == host.Notes
				if responseMatches(q, r) != want || responseMatches(host.Request{Op: op}, r) {
					t.Fatal(id, want)
				}
			}
		})
	}
}

func TestContextChecksPendingButAllowsParentHistory(t *testing.T) {
	p := displayedTurn()
	p.Status = domain.Running
	th := domain.Thread{ID: p.At.Thread, Head: 1, Epoch: p.At.Epoch, Active: p.Key, Target: p.At.Target}
	parent := displayedTurn()
	parent.At.Thread = "parent"
	r := host.Response{Timeline: &usecase.Timeline{Thread: th, Turns: []domain.Turn{parent}}, Pending: &p}
	q := host.Request{Op: host.Context, Thread: th.ID}
	show := host.Request{Op: host.Show, Thread: th.ID}
	for _, status := range []domain.Status{domain.Running, domain.Completed, domain.Interrupted, "invalid"} {
		p.Status = status
		if responseMatches(q, r) != (status != "invalid") || responseMatches(show, r) {
			t.Fatal(status)
		}
	}
	p.Status, p.Key = domain.Completed, "other"
	if responseMatches(q, r) {
		t.Fatal("stale")
	}
	r.Pending = nil
	if !responseMatches(q, r) || !responseMatches(show, r) {
		t.Fatal("committed history")
	}
}

func TestQueueViewChecksEveryItem(t *testing.T) {
	q := host.Request{Op: host.Queue, Thread: "root"}
	r := host.Response{Queue: &usecase.QueueView{Thread: "root", Items: []usecase.Submit{{Thread: "root", Key: "one"}, {Thread: "root", Key: "two"}}}}
	if !responseMatches(q, r) {
		t.Fatal("valid")
	}
	for _, bad := range []usecase.Submit{{Thread: "other", Key: "two"}, {Thread: "root"}} {
		r.Queue.Items[1] = bad
		if responseMatches(q, r) {
			t.Fatal("wrong queue item", bad)
		}
	}
}

func TestOtherOperationsCannotSupplyAReceipt(t *testing.T) {
	for _, r := range []host.Response{
		{Accepted: &domain.Effect{}}, {Outcome: &usecase.Outcome{}},
		{Enqueued: &usecase.EnqueueResult{}}, {Steered: &host.SteerResult{}},
	} {
		if responseMatches(host.Request{Op: host.Clear}, r) {
			t.Fatal(r)
		}
	}
	if !responseMatches(host.Request{Op: host.Clear}, host.Response{}) {
		t.Fatal("empty acknowledgment")
	}
}
