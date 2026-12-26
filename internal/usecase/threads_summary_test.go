package usecase

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

func TestCompactWithSummaryPreservesUTF8(t *testing.T) {
	ctx := t.Context()
	s := openWaitTestService(t, teststore.New(t), func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "ok"}, nil
	})
	if _, err := s.Send(ctx, Submit{Key: "root", Project: "/project", Provider: "codex", Text: "hello"}, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("あ", 1334)
	n, err := s.CompactWithSummary(ctx, "root", "root", long)
	if err != nil || n != 1 {
		t.Fatalf("CompactWithSummary = (%d, %v)", n, err)
	}
	var th domain.Thread
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var ok bool
		var err error
		th, ok, err = s.Threads.Thread(ctx, r, "root")
		if err == nil && !ok {
			t.Fatal("thread missing")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(th.CompactionSummary) {
		t.Fatalf("CompactionSummary is invalid UTF-8 (len=%d)", len(th.CompactionSummary))
	}
	if want := strings.Repeat("あ", 1333); th.CompactionSummary != want {
		t.Fatalf("len(CompactionSummary) = %d, want %d", len(th.CompactionSummary), len(want))
	}
}
