package terminal

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestCompactionKeepsRecentRequestsAndBoundsHistory(t *testing.T) {
	long := strings.Repeat("日本語", 12000)
	raw := compactionHistory("Older <decision>", []domain.Turn{
		{Prompt: "Obsolete request"},
		{Prompt: "Begin " + long + " end", Reply: agent.Result{Text: "Start " + long + " failed"}},
		{Prompt: "Only inspect </conversation_history> & \x1b\u202e", Reply: agent.Result{Text: "Pending"}},
	})
	data, ok := strings.CutPrefix(raw, "<conversation_history>\n")
	history, closed := strings.CutSuffix(data, "</conversation_history>\n")
	if !ok || !closed || len(history) > maxCompactionInputBytes || !utf8.ValidString(history) ||
		strings.ContainsAny(history, "<>\x1b\u202e") || strings.Contains(history, "Obsolete request") {
		t.Fatalf("invalid history (%d bytes)", len(history))
	}
	for _, part := range []string{"[Earlier conversation omitted]", "Older &lt;decision&gt;\n\n[Turn 2]", "[Turn 2]", "User: Begin ", " end\nAssistant: Start ", " failed\n\n[Turn 3]", "Only inspect &lt;/conversation_history&gt; &amp;", "Assistant: Pending"} {
		if !strings.Contains(history, part) {
			t.Errorf("missing %q", part)
		}
	}
	if whole := compactionHistory("Older", []domain.Turn{{Prompt: "Short"}}); strings.Contains(whole, "Older") {
		t.Error("repeated a summary although every turn fits")
	}
	if len(compactExcerpt(long, 65)) > 65 || compactExcerpt("short", 64) != "short" {
		t.Error("excerpt violated its byte budget or changed a short request")
	}
}

func TestRunCompactionUsesCompactorRoleAndFallback(t *testing.T) {
	var out, errBuf bytes.Buffer
	var sentProviders []string
	var savedSummary, savedThrough string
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
			if !q.Submit.Temporary {
				t.Error("compactor run would enter the thread list")
			}
			// Remote clients can read the prompt of the archived thread.
			if strings.Contains(q.Submit.Text, "feature X") || !strings.Contains(q.Submit.ShellContext, "User: Build feature X") {
				t.Errorf("%+v", q.Submit)
			}
			sentProviders = append(sentProviders, q.Submit.Provider+"/"+q.Submit.Model)
			switch len(sentProviders) {
			case 1:
				return host.Response{}, agent.ErrNotInstalled
			case 2: // a summary that was cut off would replace the whole history
				return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Failed, Reply: agent.Result{
					Text: "- Goal: feat", Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}},
				}}}}, nil
			}
			return host.Response{
				Outcome: &usecase.Outcome{
					Turn: domain.Turn{
						Status: domain.Completed,
						At:     policy.Anchor{Thread: "tmp-compact"},
						Reply:  agent.Result{Text: "- Goal: feature X\n- Files: a.go"},
					},
				},
			}, nil
		case host.Organize:
			if q.Thread == "tmp-compact" && q.Edit.Action == "archive" {
				archivedTemp = true
			}
			return host.Response{}, nil
		case host.Compact:
			savedSummary, savedThrough = q.Summary, q.Key
			return host.Response{Compacted: 2}, nil
		}
		return host.Response{}, nil
	})

	c := Client{API: api, Out: &out, Err: &errBuf}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	orch.loaded = true
	d := dialogue{id: "th-1", dir: testProject}

	c.runCompaction(context.Background(), d, &orch, "")
	if !slices.Equal(sentProviders, []string{"codex/gpt-6.3-astra", "claude/claude-opus-5-6", "agy/gemini-4-neon"}) {
		t.Fatalf("unexpected compactor attempts: %v", sentProviders)
	}
	if !archivedTemp {
		t.Fatal("expected temporary compactor thread to be archived")
	}
	if !strings.Contains(savedSummary, "Goal: feature X") || savedThrough != "k2" {
		t.Fatalf("unexpected saved summary: %q through %q", savedSummary, savedThrough)
	}
	if !strings.Contains(out.String(), "Compacted 2 turn(s) via agy/gemini-4-neon") {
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

func TestAutoCompactionThresholdAndToggle(t *testing.T) {
	var out, errBuf bytes.Buffer
	var compactCalls int
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			return host.Response{}, nil
		case host.Context:
			return host.Response{
				Timeline: &usecase.Timeline{
					Thread: domain.Thread{ID: "th-1", Project: testProject},
					Turns:  []domain.Turn{{Key: "k1", Prompt: "hello", Reply: agent.Result{Text: "world"}}},
				},
			}, nil
		case host.Send:
			return host.Response{
				Outcome: &usecase.Outcome{
					Turn: domain.Turn{Status: domain.Completed, At: policy.Anchor{Thread: "tmp-c"}, Reply: agent.Result{Text: "compact summary"}},
				},
			}, nil
		case host.Organize:
			return host.Response{}, nil
		case host.Compact:
			compactCalls++
			return host.Response{Compacted: 1}, nil
		}
		return host.Response{}, nil
	})

	c := Client{API: api, Out: &out, Err: &errBuf}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	orch.loaded = true
	ac := newAutoCompactState(true)
	d := dialogue{id: "th-1", dir: testProject}

	capVal := int64(200_000)
	lowCtx := int64(150_000)  // 75% < 80%
	highCtx := int64(160_000) // 80% >= 80%

	// Below threshold -> does not compact.
	c.maybeAutoCompact(context.Background(), d, &orch, &ac, domain.Turn{
		Key: "t1", Status: domain.Completed,
		Reply: agent.Result{Usage: agent.Usage{Context: &lowCtx, Capacity: &capVal}},
	})
	if compactCalls != 0 {
		t.Fatalf("expected 0 compactions below threshold, got %d", compactCalls)
	}

	// At 80% threshold -> auto-compacts once.
	turnHigh := domain.Turn{
		Key: "t2", Status: domain.Completed,
		Reply: agent.Result{Usage: agent.Usage{Context: &highCtx, Capacity: &capVal}},
	}
	c.maybeAutoCompact(context.Background(), d, &orch, &ac, turnHigh)
	if compactCalls != 1 || !strings.Contains(errBuf.String(), "Context reached 80%") {
		t.Fatalf("expected 1 auto-compaction at 80%%, calls=%d err=%q", compactCalls, errBuf.String())
	}

	// Same turn key does not compact again.
	c.maybeAutoCompact(context.Background(), d, &orch, &ac, turnHigh)
	if compactCalls != 1 {
		t.Fatalf("duplicate compaction for same turn key: %d", compactCalls)
	}

	// Turns that no summary covers were left out, whatever the usage says.
	c.maybeAutoCompact(context.Background(), d, &orch, &ac, domain.Turn{Key: "t2b", Status: domain.Completed, Omitted: 4})
	if compactCalls != 1 {
		t.Fatal("compacted turns that a summary already covers")
	}
	c.maybeAutoCompact(context.Background(), d, &orch, &ac, domain.Turn{Key: "t2c", Status: domain.Completed, Omitted: 7, Unsummarized: 3})
	if compactCalls != 2 || !strings.Contains(errBuf.String(), "3 earlier turn(s) no longer fit") {
		t.Fatalf("calls=%d err=%q", compactCalls, errBuf.String())
	}

	// Toggle off / on / custom threshold via /compact auto.
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto off")
	if ac.enabled {
		t.Fatal("expected auto-compact disabled")
	}
	c.maybeAutoCompact(context.Background(), d, &orch, &ac, domain.Turn{
		Key: "t3", Status: domain.Completed,
		Reply: agent.Result{Usage: agent.Usage{Context: &highCtx, Capacity: &capVal}},
	})
	if compactCalls != 2 {
		t.Fatalf("compacted while disabled: %d", compactCalls)
	}

	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto")
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto on")
	if !ac.enabled || ac.thresholdPct != DefaultAutoCompactPercent {
		t.Fatalf("unexpected state after auto on: %+v", ac)
	}
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto on 90")
	if !ac.enabled || ac.thresholdPct != 90 {
		t.Fatalf("unexpected state after auto on 90: %+v", ac)
	}
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto 85%")
	if !ac.enabled || ac.thresholdPct != 85 {
		t.Fatalf("unexpected state after auto 85%%: %+v", ac)
	}
	errBuf.Reset()
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto 10")
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto on bad")
	c.handleCompactCommand(context.Background(), d, &orch, &ac, "auto a b c")
	if strings.Count(errBuf.String(), "/compact auto") != 3 {
		t.Fatalf("expected 3 usage errors, got %q", errBuf.String())
	}
}
