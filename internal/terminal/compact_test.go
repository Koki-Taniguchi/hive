package terminal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestRunCompactionUsesCompactorRoleAndFallback(t *testing.T) {
	var out, errBuf bytes.Buffer
	var sentProviders []string
	var savedSummary string
	archivedTemp := false

	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			return host.Response{}, nil
		case host.Context:
			return host.Response{
				Timeline: &usecase.Timeline{
					Thread: domain.Thread{ID: "th-1", Project: testProject},
					Turns: []domain.Turn{
						{Key: "k1", Prompt: "Build feature X", Reply: agent.Result{Text: "Implemented X in a.go"}},
						{Key: "k2", Prompt: "Add tests", Reply: agent.Result{Text: "Added unit tests"}},
					},
				},
			}, nil
		case host.Send:
			sentProviders = append(sentProviders, q.Submit.Provider+"/"+q.Submit.Model)
			if len(sentProviders) == 1 {
				return host.Response{}, agent.ErrNotInstalled
			}
			return host.Response{
				Outcome: &usecase.Outcome{
					Turn: domain.Turn{
						At:    policy.Anchor{Thread: "tmp-compact"},
						Reply: agent.Result{Text: "- Goal: feature X\n- Files: a.go"},
					},
				},
			}, nil
		case host.Organize:
			if q.Thread == "tmp-compact" && q.Edit.Action == "archive" {
				archivedTemp = true
			}
			return host.Response{}, nil
		case host.Compact:
			savedSummary = q.Summary
			return host.Response{Compacted: 2}, nil
		}
		return host.Response{}, nil
	})

	c := Client{API: api, Out: &out, Err: &errBuf}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	orch.loaded = true
	d := dialogue{id: "th-1", dir: testProject}

	c.runCompaction(context.Background(), d, &orch, "")
	if len(sentProviders) != 2 || sentProviders[0] != "codex/gpt-6.3-astra" || sentProviders[1] != "claude/opus" {
		t.Fatalf("unexpected compactor attempts: %v", sentProviders)
	}
	if !archivedTemp {
		t.Fatal("expected temporary compactor thread to be archived")
	}
	if !strings.Contains(savedSummary, "Goal: feature X") {
		t.Fatalf("unexpected saved summary: %q", savedSummary)
	}
	if !strings.Contains(out.String(), "Compacted 2 turn(s) via claude/opus") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	// Boundary-only mode skips LLM.
	out.Reset()
	errBuf.Reset()
	savedSummary = "stale"
	c.runCompaction(context.Background(), d, &orch, "--boundary")
	if savedSummary != "" {
		t.Fatalf("expected empty summary for --boundary, got %q", savedSummary)
	}

	// Invalid arg & missing thread & fallback on non-retryable error.
	c.runCompaction(context.Background(), dialogue{dir: testProject}, &orch, "")
	c.runCompaction(context.Background(), d, &orch, "--bad")
	errAPI := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Turns: []domain.Turn{{Key: "k1", Prompt: "hi", Reply: agent.Result{Text: "ok"}}}}}, nil
		case host.Send:
			return host.Response{}, errors.New("boom")
		case host.Compact:
			return host.Response{Compacted: 1}, nil
		}
		return host.Response{}, nil
	})
	c.API = errAPI
	c.runCompaction(context.Background(), d, &orch, "")
	if !strings.Contains(errBuf.String(), "falling back to boundary compaction") {
		t.Fatalf("expected fallback warning, got %q", errBuf.String())
	}

	// Verify /team set orchestrator syncs compactor when compactor was not separately customized.
	out.Reset()
	c.handleTeam(context.Background(), &orch, &d, "set orchestrator claude/opus high")
	comp, _ := domain.RoleByID(orch.roles, "compactor")
	if comp.Primary.Provider != "claude" || comp.Primary.Model != "opus" || comp.Primary.Effort != policy.EffortHigh {
		t.Fatalf("compactor did not follow orchestrator set: %+v", comp)
	}
}
