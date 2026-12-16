package usecase

import (
	"context"
	"errors"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/domain/tx"
	"hive/internal/history"
	"hive/internal/policy"
)

// dispatch contains values read at one snapshot. It never contains a live
// transaction, cursor or reference into a repository's mutable state.
type dispatch struct {
	receipt    domain.Receipt
	before     domain.Thread
	connection agent.Connection
	request    agent.Request
	outcome    Outcome
	notes      map[string]string
	past       []domain.Turn
	window     int
}

func (s *Service) admit(ctx context.Context, r tx.ReadOnlyTx, want domain.Receipt, busy bool) (Outcome, error) {
	rec, seen, err := s.Receipts.Receipt(ctx, r, want.Key)
	if err != nil {
		return Outcome{}, err
	}
	switch policy.Admit(seen, rec == want, busy) {
	case policy.Conflict:
		return Outcome{}, domain.ErrConflict
	case policy.Busy:
		return Outcome{}, domain.ErrBusy
	case policy.Replay:
		x, ok, err := s.Conversation.Turn(ctx, r, want.Key)
		if err != nil {
			return Outcome{}, err
		}
		if !ok || x.At.Thread != want.Thread {
			return Outcome{}, errors.New("receipt has no matching turn")
		}
		return Outcome{Turn: x, Replayed: true}, nil
	}
	return Outcome{}, nil
}

func (s *Service) prepare(ctx context.Context, r tx.ReadOnlyTx, c Submit, held bool, d *dispatch) error {
	var err error
	d.outcome, err = s.admit(ctx, r, d.receipt, !held)
	if err != nil || d.outcome.Replayed {
		return err
	}
	id := d.receipt.Thread
	thread, ok, err := s.Threads.Thread(ctx, r, id)
	if err != nil {
		return err
	}
	if c.Thread == "" {
		if ok {
			return domain.ErrConflict
		}
		thread = domain.Thread{ID: id, Project: c.Project, Epoch: 1}
	} else if !ok {
		return domain.ErrMissing
	}
	if thread.Active != "" {
		return domain.ErrBusy
	}
	d.before = thread
	conn, err := s.resolve(thread, c.Provider, c.Model)
	if err != nil {
		return err
	}
	d.connection = conn
	var notes domain.Memory
	if c.IncludeMemory {
		notes, err = s.Memories.Memory(ctx, r, thread.Project)
		if err != nil {
			return err
		}
	}
	at := thread.Anchor(conn.Target, notes.Revision)
	prev, err := s.Sessions.Session(ctx, r, id, conn.Target)
	if err != nil {
		return err
	}
	if prev.At.Target == conn.Target {
		d.window = prev.Window
	}
	room := d.window == 0 || prev.Used <= history.Available(d.window)-len(c.Text)
	route := policy.Select(at, prev, conn.Resumable && !c.ForceHandoff && room)
	d.outcome.Turn = domain.Turn{Key: c.Key, At: at, Route: route, Prompt: c.Text, Status: domain.Running}
	d.request = agent.Request{Key: c.Key, Dir: thread.Project, Model: conn.Target.Model, Prompt: c.Text}
	if route == policy.Resume {
		d.request.ResumeID = prev.ID
		return nil
	}
	d.notes = notes.Notes
	if route == policy.Handoff {
		d.past, err = s.Conversation.History(ctx, r, id)
	}
	return err
}

// Selecting, escaping and measuring a long history must not block unrelated
// transactions. Drop the large working set before calling the provider.
func (d *dispatch) buildContext(c Submit) error {
	if d.request.ResumeID != "" {
		return nil
	}
	var exchanges []history.Exchange
	for _, v := range d.past {
		if v.At.Epoch == d.before.Epoch {
			exchanges = append(exchanges, history.Exchange{User: v.Prompt, Assistant: v.Reply.Text, Outcome: string(v.Status)})
		}
	}
	var err error
	d.request.Context, d.outcome.Turn.Omitted, err = history.Build(c.Text, exchanges, d.notes, d.window, c.HistoryBudget)
	d.notes = nil
	d.past = nil
	return err
}

var ErrChanged = errors.New("thread or notes changed while preparing the turn, retry with current state")

func (s *Service) submit(ctx context.Context, w tx.WritableTx, c Submit, d *dispatch) error {
	id := d.receipt.Thread
	_, busy, err := s.Outbox.FindEffect(ctx, w, id)
	if err != nil {
		return err
	}
	prior, err := s.admit(ctx, w, d.receipt, busy)
	if err != nil {
		return err
	}
	if prior.Replayed {
		d.outcome = prior
		return nil
	}

	// A concurrent configure, clear or note edit must not authorize a prompt
	// built for a different snapshot. No external operation has happened yet.
	current, exists, err := s.Threads.Thread(ctx, w, id)
	if err != nil {
		return err
	}
	if exists != (c.Thread != "") || (exists && current != d.before) {
		return ErrChanged
	}
	turn := d.outcome.Turn
	thread := d.before
	if c.IncludeMemory {
		memory, err := s.Memories.Memory(ctx, w, thread.Project)
		if err != nil {
			return err
		}
		if memory.Revision != turn.At.Memory {
			return ErrChanged
		}
	}
	turn.Started = s.Now().UTC()
	thread.Target = d.connection.Target
	thread.Updated = turn.Started
	thread.Active = c.Key
	thread.Head++
	if err := s.Threads.SaveThread(ctx, w, thread); err != nil {
		return err
	}
	if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
		return err
	}
	if err := s.Receipts.InsertReceipt(ctx, w, d.receipt); err != nil {
		return err
	}
	if err := s.Outbox.Reserve(ctx, w, domain.Effect{Thread: id, Key: c.Key}); err != nil {
		return err
	}
	d.outcome.Turn = turn
	return nil
}
