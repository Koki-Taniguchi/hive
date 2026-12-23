package usecase

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
)

type ThreadChange struct {
	Action string `json:"action"`
	Value  string `json:"value,omitempty"`
}

func (s *Service) visibleThread(t domain.Thread) domain.Thread {
	t.Layout.Position = t.Layout.At(s.Now().UTC())
	return t
}

// Organize changes only presentation state. It never switches native sessions
// or rewrites conversation records. Quiescence is checked in the same write.
func (s *Service) Organize(ctx context.Context, id string, change ThreadChange) error {
	if !domain.ValidKey(id) {
		return errors.New("invalid thread ID")
	}
	return s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		thread, ok, err := s.Threads.Thread(ctx, w, id)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrMissing
		}
		now := s.Now().UTC()
		switch change.Action {
		case "rename":
			if err := catalog.ValidateTitle(change.Value); err != nil {
				return err
			}
			thread.Title = strings.TrimSpace(change.Value)
		case "retitle":
			history, err := s.Conversation.History(ctx, w, id)
			if err != nil {
				return err
			}
			if len(history) == 0 {
				return errors.New("no prompt to generate a title from")
			}
			thread.Title = catalog.Title(history[0].Prompt)
		default:
			var until time.Time
			if change.Action == "snooze" && change.Value == "reset" {
				limit, err := s.lastLimit(ctx, w, thread)
				if err != nil {
					return err
				}
				if until, ok = limit.Reset(); !ok || !until.After(now) {
					return errors.New("next reset time for the quota that paused this conversation is unknown; specify a duration")
				}
			} else if change.Action == "snooze" {
				until, err = catalog.Deadline(change.Value, now)
				if err != nil {
					return err
				}
			}
			waiting, err := s.Queues.Queue(ctx, w, id)
			if err != nil {
				return err
			}
			busy := thread.Active != "" || len(waiting.Keys) != 0
			thread.Layout, err = thread.Layout.Move(change.Action, until, now, busy)
			if err != nil {
				return err
			}
		}
		return s.Threads.SaveThread(ctx, w, thread)
	})
}

// Find obtains a consistent snapshot. It copies only string references for
// full-text matching, then releases the transaction before scanning the text.
// Ordinary listings never open the conversation repository.
func (s *Service) Find(ctx context.Context, q catalog.Query) ([]domain.Thread, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if q.Project != "" && !domain.ValidProject(q.Project) {
		return nil, errors.New("invalid project path")
	}
	type candidate struct {
		thread domain.Thread
		text   []string
	}
	var candidates []candidate
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		rows, err := s.Threads.Threads(ctx, r)
		if err != nil {
			return err
		}
		now := s.Now().UTC()
		for _, t := range rows {
			t.Layout.Position = t.Layout.At(now)
			if !q.Includes(t.Layout.Position, t.Project, t.Active != "") {
				continue
			}
			item := candidate{thread: t}
			if q.Text != "" {
				item.text = []string{t.ID, t.Title, t.Project, t.Dir(), t.Workspace.Branch, t.Target.Provider, t.Target.Model}
				turns, err := s.Conversation.History(ctx, r, t.ID)
				if err != nil {
					return err
				}
				for _, turn := range turns {
					item.text = append(item.text, turn.Prompt, turn.Reply.Text)
					for _, extra := range turn.Steers {
						item.text = append(item.text, extra.Text)
					}
				}
			}
			candidates = append(candidates, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var pinned, other []domain.Thread
	for _, c := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !q.Matches(c.text...) {
			continue
		}
		if c.thread.Layout.Pinned {
			pinned = append(pinned, c.thread)
		} else {
			other = append(other, c.thread)
		}
	}
	return append(pinned, other...), nil
}
