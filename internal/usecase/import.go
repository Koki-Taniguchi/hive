package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/transcript"
)

var ErrDiverged = errors.New("hive or source history has diverged; pass --fork-session to import as a separate conversation")

type ImportResult struct {
	Thread  string `json:"thread"`
	Added   int    `json:"added"`
	Omitted int    `json:"omitted"`
}

// ImportSource is the already decoded, immutable view of one branch.
// Select can be expensive. It must never run inside a repository transaction.
type ImportSource interface {
	Provider() string
	Directory() string
	Key(project string) string
	Opening() string
	Select(previous transcript.Cursor) (transcript.Selection, error)
}

// Import never dispatches a turn. Only a caller-selected project may be used
// for a future send. A transcript cannot select a different working directory.
func (s *Service) Import(ctx context.Context, project string, src ImportSource, fork bool) (ImportResult, error) {
	if !domain.ValidProject(project) || src.Directory() != project || !transcript.Supported(src.Provider()) {
		return ImportResult{}, errors.New("session does not belong to the selected project")
	}
	c, err := s.Agents.Resolve(src.Provider(), "")
	if err != nil {
		return ImportResult{}, err
	}
	id := src.Key(project)
	var selected transcript.Selection
	if fork {
		selected, err = src.Select(transcript.Cursor{})
		if err != nil {
			return ImportResult{}, err
		}
		if len(selected.Cursor.Digest) < 16 {
			return ImportResult{}, transcript.ErrFormat
		}
		id += "-" + selected.Cursor.Digest[:16]
	}
	if !domain.ValidKey(id) {
		return ImportResult{}, transcript.ErrFormat
	}
	release, held, err := s.Locks.TryThreadLock(ctx, id)
	if err != nil {
		return ImportResult{}, err
	}
	if !held {
		return ImportResult{}, domain.ErrBusy
	}
	defer release()
	var before domain.Thread
	var found bool
	err = s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var e error
		before, found, e = s.Threads.Thread(ctx, r, id)
		return e
	})
	if err != nil {
		return ImportResult{}, err
	}
	old := before.Import
	if found && (old.Provider != src.Provider() || before.Project != project) {
		return ImportResult{}, domain.ErrConflict
	}
	if before.Layout.Section == catalog.Archived {
		return ImportResult{}, catalog.ErrArchived
	}
	if !fork || found {
		selected, err = src.Select(transcript.Cursor{Read: old.Read, Digest: old.Digest})
		if errors.Is(err, transcript.ErrChanged) {
			return ImportResult{}, ErrDiverged
		}
		if err != nil {
			return ImportResult{}, err
		}
	}
	result := ImportResult{Thread: id, Added: len(selected.Messages), Omitted: selected.Omitted}
	if result.Added == 0 {
		return result, nil
	}
	if found && (before.Head != old.Head || before.Epoch != old.Epoch) {
		return ImportResult{}, ErrDiverged
	}
	t := before
	if !found {
		t = domain.Thread{ID: id, Project: project, Epoch: 1, Title: catalog.Title(src.Opening()), Target: c.Target}
	}
	turns := importTurns(&t, c.Target, selected, s.Now().UTC())
	t.Import = domain.ImportState{Provider: src.Provider(), Digest: selected.Cursor.Digest, Read: selected.Cursor.Read, Omitted: old.Omitted + selected.Omitted, Head: t.Head, Epoch: t.Epoch}
	t.Layout = t.Layout.Wake()
	err = s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		current, exists, err := s.Threads.Thread(ctx, w, id)
		if err != nil {
			return err
		}
		if exists != found || current != before {
			return ErrChanged
		}
		if _, busy, err := s.Outbox.FindEffect(ctx, w, id); err != nil {
			return err
		} else if busy || current.Active != "" {
			return domain.ErrBusy
		}
		if err := s.requireEmptyQueue(ctx, w, id); err != nil {
			return err
		}
		for _, turn := range turns {
			receipt := domain.Receipt{Key: turn.Key, Thread: id, Fingerprint: "import:" + selected.Cursor.Digest}
			if err := s.Receipts.InsertReceipt(ctx, w, receipt); err != nil {
				return err
			}
			if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
				return err
			}
		}
		return s.Threads.SaveThread(ctx, w, t)
	})
	if err != nil {
		return ImportResult{}, err
	}
	return result, nil
}

// Assign new hive identities only after the text has been grouped. Imported
// messages do not carry a native session, an execution grant or a tool state.
func importTurns(t *domain.Thread, target policy.Target, in transcript.Selection, now time.Time) []domain.Turn {
	exchanges := in.Exchanges(now)
	turns := make([]domain.Turn, len(exchanges))
	for i, x := range exchanges {
		key := t.ID
		if t.Head > 0 {
			key = fmt.Sprintf("%s-%d", t.ID, t.Head)
		}
		v := domain.Turn{Key: key, At: t.Anchor(target, 0), Prompt: x.Prompt, Started: x.Started, Ended: x.Ended, Route: policy.Imported, Status: domain.Interrupted}
		if x.Answered {
			v.Status = domain.Completed
			v.Reply.Text = x.Reply
		}
		turns[i] = v
		t.Head++
		if v.Ended.After(t.Updated) {
			t.Updated = v.Ended
		}
	}
	return turns
}
