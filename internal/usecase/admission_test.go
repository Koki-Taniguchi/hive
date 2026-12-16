package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/domain/tx"
	"hive/internal/usecase"
)

type interleave struct {
	tx.Runner
	before func()
}

func (t *interleave) RunWritable(ctx context.Context, f func(tx.WritableTx) error) error {
	if t.before != nil {
		advance := t.before
		t.before = nil
		advance()
	}
	return t.Runner.RunWritable(ctx, f)
}

func TestSnapshotChangeBeforeCommit(t *testing.T) {
	for _, kind := range []string{"notes", "configure", "clear", "receipt"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			ctx := t.Context()
			executed := 0
			var last agent.Request
			f := runFunc(func(_ context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
				executed++
				last = r
				return agent.Result{Session: "session"}, nil
			})
			s, other := open(t, dir, f), open(t, dir, f)
			v := "stale"
			if err := s.EditNote(ctx, "/project", "key", &v); err != nil {
				t.Fatal(err)
			}
			send(t, s, first("one"))
			s.Tx = &interleave{Runner: s.Tx, before: func() {
				var err error
				switch kind {
				case "notes":
					v = "current"
					err = other.EditNote(ctx, "/project", "key", &v)
				case "configure":
					err = other.Configure(ctx, "one", "b", "new")
				case "clear":
					err = other.Clear(ctx, "one")
				case "receipt":
					send(t, other, first("two"))
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			req := usecase.Submit{Thread: "one", Key: "two", Text: "follow", IncludeMemory: true}
			_, err := s.Send(ctx, req, agent.Hooks{Started: func(string, string) { t.Fatal("admission was not committed") }})
			want, calls := usecase.ErrChanged, 1
			if kind == "receipt" {
				want, calls = domain.ErrConflict, 2
			}
			if !errors.Is(err, want) || executed != calls {
				t.Fatal(err, executed)
			}
			line, err := s.Show(ctx, "one")
			if err != nil || line.Thread.Active != "" || len(line.Turns) != 1 {
				t.Fatal(line, err)
			}
			if kind == "receipt" {
				return
			}
			out := send(t, s, req)
			if out.Replayed || executed != 2 {
				t.Fatal(out, executed)
			}
			switch kind {
			case "notes":
				if strings.Contains(last.Context, "stale") || !strings.Contains(last.Context, "current") {
					t.Fatal(last)
				}
			case "configure":
				if last.Model != "new" || out.Turn.At.Target.Provider != "b" {
					t.Fatal(last)
				}
			case "clear":
				if strings.Contains(last.Context, "alpha") || out.Turn.At.Epoch != 2 {
					t.Fatal(last)
				}
			}
		})
	}
}
