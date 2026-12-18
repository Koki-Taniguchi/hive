package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/repository"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/queue"
)

// A queue may have changed after reading a prompt. A rejected claim
// must be read-only even if the surrounding transaction would roll back.
type claimQueue struct {
	repository.Queues
	order  queue.State
	item   domain.Submission
	found  bool
	writes int
}

func (s *claimQueue) Queue(context.Context, tx.ReadOnlyTx, string) (queue.State, error) {
	return s.order, nil
}
func (s *claimQueue) Queued(context.Context, tx.ReadOnlyTx, string) (domain.Submission, bool, error) {
	return s.item, s.found, nil
}
func (s *claimQueue) RemoveQueued(context.Context, tx.WritableTx, domain.Effect) error {
	s.writes++
	return nil
}
func (s *claimQueue) SaveQueue(context.Context, tx.WritableTx, string, queue.State) error {
	s.writes++
	return nil
}

func TestClaimRejectsChangedOrderAndPayloadBeforeWriting(t *testing.T) {
	c := Submit{Thread: "thread", Key: "key", Text: "payload"}
	for _, tc := range []struct {
		name   string
		change func(*claimQueue)
		want   error
	}{
		{"paused", func(q *claimQueue) { q.order.Owner = "" }, ErrQueueChanged},
		{"reordered", func(q *claimQueue) { q.order.Keys = []string{"other", "key"} }, ErrQueueChanged},
		{"edited", func(q *claimQueue) { q.item.Text = "other" }, ErrQueueChanged},
		{"missing", func(q *claimQueue) { q.found = false }, queue.ErrMissing},
		{"thread", func(q *claimQueue) { q.item.Thread = "other" }, queue.ErrMissing},
		{"key", func(q *claimQueue) { q.item.Key = "other" }, queue.ErrMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &claimQueue{order: queue.State{Owner: "S", Keys: []string{"key"}}, item: domain.Submission(c), found: true}
			tc.change(q)
			s := Service{Queues: q}
			if err := s.claim(t.Context(), tx.Writable{}, c, "S"); !errors.Is(err, tc.want) || q.writes != 0 {
				t.Fatal(err, q.writes)
			}
		})
	}
}

func TestRemoveRequiresKeyInOrder(t *testing.T) {
	q := new(claimQueue)
	s := Service{Queues: q}
	if err := s.removeWaiting(t.Context(), tx.Writable{}, queue.State{}, Submit{Thread: "t", Key: "k"}); !errors.Is(err, queue.ErrMissing) || q.writes != 0 {
		t.Fatal(err, q.writes)
	}
}
