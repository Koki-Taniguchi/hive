package memimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type fakeExecutor func(ctx context.Context, req host.Request, ev host.Events) (host.Response, error)

func (f fakeExecutor) Call(ctx context.Context, req host.Request, ev host.Events) (host.Response, error) {
	return f(ctx, req, ev)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceFSProbe(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "Makefile"), "# comment\n.PHONY: build\nVERSION := 1.0\nbuild coverage-unit:\n\tgo test ./...\n")
	writeTestFile(t, filepath.Join(dir, "internal", "app", "service.go"), "package app\ntype ServiceManager struct{}\n")
	writeTestFile(t, filepath.Join(dir, "node_modules", "ignored.js"), "const HiddenSym = 1;\n")

	probe := NewWorkspaceFS(dir)
	if !probe.PathExists("internal/app/service.go") || !probe.PathExists("./Makefile") {
		t.Fatal("expected existing workspace paths to return true")
	}
	if probe.PathExists("../etc/passwd") || probe.PathExists("internal/missing.go") || probe.PathExists("") {
		t.Fatal("expected escaping or missing paths to return false")
	}
	if !probe.PathExists(filepath.Join(dir, "Makefile")) {
		t.Fatal("expected absolute path inside workspace to return true")
	}
	if probe.PathExists("/etc/passwd") {
		t.Fatal("expected absolute path outside workspace to return false")
	}
	if !probe.HasMakeTarget("build") || !probe.HasMakeTarget("coverage-unit") || probe.HasMakeTarget("VERSION") || probe.HasMakeTarget("missing") {
		t.Fatal("unexpected Makefile target lookup result")
	}
	if !probe.HasSymbol("ServiceManager") || probe.HasSymbol("ServiceManag") || probe.HasSymbol("HiddenSym") {
		t.Fatal("unexpected symbol lookup result")
	}
}

func TestCollectFourCLIsAndRunTwoLayerVerification(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "work", "demo")
	writeTestFile(t, filepath.Join(project, "Makefile"), "test:\n\tgo test ./...\n")
	writeTestFile(t, filepath.Join(project, "go.mod"), "module example.com/demo\ngo 1.27.5\n")
	writeTestFile(t, filepath.Join(project, "internal", "core.go"), "package internal\ntype DemoEngine struct{}\n")

	// 1) Claude memory dir + repo doc.
	claudeDir := filepath.Join(home, ".claude", "projects", encodeClaudeProject(project), "memory")
	writeTestFile(t, filepath.Join(claudeDir, "MEMORY.md"), "# Index\n- [Arch](arch.md) — link\n- Run make test before every commit.\n")
	writeTestFile(t, filepath.Join(claudeDir, "arch.md"), "---\nname: arch\ndescription: Architecture rules\n---\nUse internal/core.go with `DemoEngine` and keep go.mod clean.\n")
	writeTestFile(t, filepath.Join(claudeDir, "stale.md"), "## Stale\nEdit internal/deleted_old.go for routing.\n")
	writeTestFile(t, filepath.Join(project, "CLAUDE.md"), "## Conventions\nAlways write unit tests for internal/core.go.\n")

	// 2) Codex memory + AGENTS.md.
	writeTestFile(t, filepath.Join(home, ".codex", "memories", "demo-notes.md"), "## Demo\nIn "+project+" run make test for validation.\n")
	writeTestFile(t, filepath.Join(home, ".codex", "memories", "unrelated.md"), "## Other\nUnrelated repo rule for completely different workspace.\n")
	writeTestFile(t, filepath.Join(project, "AGENTS.md"), "## Codex Rules\nDo not break go.mod stdlib constraint.\n")

	// 3) Antigravity brain transcript + markdown artifact + GEMINI.md.
	agyBrain := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-1")
	txLines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\n今後はコミット前に必ず make test を実行する\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"GENERIC","content":"Read ` + filepath.Join(project, "internal", "core.go") + `"}`,
	}, "\n") + "\n"
	writeTestFile(t, filepath.Join(agyBrain, ".system_generated", "logs", "transcript.jsonl"), txLines)
	writeTestFile(t, filepath.Join(agyBrain, "notes.md"), "## Agy Note\nKeep `DemoEngine` inside internal/core.go.\n")
	writeTestFile(t, filepath.Join(project, "GEMINI.md"), "## Gemini\nCheck Makefile before running builds.\n")

	// 4) Pi repo doc.
	writeTestFile(t, filepath.Join(project, ".pi", "rules.md"), "## Pi Rule\nKeep internal/core.go free of third-party deps.\n")

	getenv := func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}

	cands, stats, err := Collect(context.Background(), project, nil, getenv)
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if stats.FilesRead < 7 || stats.SessionsScanned < 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	for _, src := range []string{"claude", "codex", "agy", "pi"} {
		found := false
		for _, c := range cands {
			if string(c.Source) == src {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected candidates from source %q, got stats=%+v", src, stats.PerSource)
		}
	}
	for _, c := range cands {
		if strings.Contains(c.Text, "Unrelated repo rule") {
			t.Fatalf("unrelated codex memory leaked into project candidates: %+v", c)
		}
	}

	// Test DryRun JSON output.
	var dryBuf bytes.Buffer
	status, failure := domain.Completed, ""
	var limit *agent.StopLimit
	var broken bool // the first reply
	const lead = "Checking [1]. "
	sends := 0
	memState := domain.Memory{Project: project, Revision: 1, Notes: map[string]string{}}
	api := fakeExecutor(func(_ context.Context, req host.Request, _ host.Events) (host.Response, error) {
		switch req.Op {
		case host.Notes:
			cp := memState.Clone()
			return host.Response{Memory: &cp}, nil
		case host.Send:
			if !strings.Contains(req.Submit.Text, "<imported_memory") {
				t.Errorf("LLM prompt missing NFR-08 <imported_memory> wrapper")
			}
			reply := `[{"name":"demo-engine","text":"Keep DemoEngine inside internal/core.go","status":"verified","reason":"verified file & type"},{"name":"stale-route","text":"Edit internal/deleted_old.go","status":"stale","reason":"file does not exist"}]`
			if sends++; broken && sends == 1 {
				reply = "Sorry."
			}
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: status, Failure: failure, Reply: agent.Result{Text: lead + reply, FinalOffset: len(lead), Usage: agent.Usage{Limit: limit}}}}}, nil
		case host.EditNote:
			if req.Expected != nil && *req.Expected != memState.Revision {
				return host.Response{}, domain.ErrMemoryChanged
			}
			memState.Revision++
			memState.Notes[req.Name] = *req.Value
			return host.Response{}, nil
		}
		return host.Response{}, nil
	})

	drySum, err := Run(context.Background(), Options{Project: project, DryRun: true, JSON: true, Getenv: getenv}, api, &dryBuf)
	if err != nil {
		t.Fatalf("DryRun failed: %v", err)
	}
	if !drySum.DryRun || len(drySum.Saved) != 0 {
		t.Fatalf("DryRun unexpectedly saved notes: %+v", drySum)
	}
	var parsed Summary
	if err := json.Unmarshal(dryBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("DryRun JSON invalid: %v\n%s", err, dryBuf.String())
	}

	// Test Full 2-layer Run (Local + LLM) saving only verified notes.
	var runBuf bytes.Buffer
	fullSum, err := Run(context.Background(), Options{Project: project, Getenv: getenv}, api, &runBuf)
	if err != nil {
		t.Fatalf("Full Run failed: %v", err)
	}
	if !fullSum.UsedLLM || len(fullSum.Saved) != 1 || fullSum.Saved[0] != "demo-engine" || len(fullSum.Dropped) != 1 {
		t.Fatalf("unexpected full summary: %+v\noutput:\n%s", fullSum, runBuf.String())
	}
	if memState.Notes["demo-engine"] != "Keep DemoEngine inside internal/core.go" {
		t.Fatalf("saved note mismatch: %+v", memState.Notes)
	}

	// A turn that did not finish must report why, even with a usable reply.
	status, failure = domain.Failed, "config/read rejected by provider (code -32603)"
	revision := memState.Revision
	sends = 0
	if _, err := Run(context.Background(), Options{Project: project, Getenv: getenv}, api, io.Discard); err == nil || !strings.Contains(err.Error(), "(failed: "+failure+")") || memState.Revision != revision || sends != 2 {
		t.Fatalf("failed turn: %v after %d", err, sends)
	}
	// Neither a stopped turn nor an exhausted limit gets better at once.
	for _, stop := range []domain.Status{domain.Interrupted, domain.Failed} {
		sends, status, limit = 0, stop, &agent.StopLimit{Kind: agent.UsageLimit}
		if _, err := Run(context.Background(), Options{Project: project, Getenv: getenv}, api, io.Discard); err == nil || sends != 1 {
			t.Fatalf("%s: %v after %d", stop, err, sends)
		}
	}
	// The second try can succeed.
	sends, status, failure, limit, broken = 0, domain.Completed, "", nil, true
	var retryBuf bytes.Buffer
	if sum, err := Run(context.Background(), Options{Project: project, Getenv: getenv}, api, &retryBuf); err != nil || sends != 2 || len(sum.Verified) != 1 || !strings.Contains(retryBuf.String(), "no JSON array found in verification reply\nTrying once more...") {
		t.Fatalf("%v after %d\n%s", err, sends, retryBuf.String())
	}

	// Test --no-llm local-only run.
	var localBuf bytes.Buffer
	localSum, err := Run(context.Background(), Options{Project: project, NoLLM: true, Getenv: getenv}, api, &localBuf)
	if err != nil {
		t.Fatalf("NoLLM Run failed: %v", err)
	}
	if localSum.UsedLLM || len(localSum.Saved) == 0 {
		t.Fatalf("unexpected local summary: %+v", localSum)
	}

	// Test invalid provider rejection.
	if _, _, err := Collect(context.Background(), project, []string{"bogus"}, getenv); err == nil {
		t.Fatal("expected error for unknown provider")
	}
}

func TestManyCandidatesAreCheckedInParts(t *testing.T) {
	project := t.TempDir()
	for i := range 100 {
		writeTestFile(t, filepath.Join(project, ".pi", fmt.Sprintf("rule-%03d.md", i)), fmt.Sprintf("## Rule %d\nAlways keep the unique behaviour number %d as it is today.\n", i, i))
	}
	getenv := func(string) string { return filepath.Join(project, "no-home") }
	var mu sync.Mutex
	var running, most, sends, saves int
	var fail string
	api := fakeExecutor(func(ctx context.Context, req host.Request, _ host.Events) (host.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Op {
		case host.Notes:
			return host.Response{Memory: &domain.Memory{Project: project}}, nil
		case host.EditNote:
			if saves++; saves == 2 {
				return host.Response{}, errors.New("project memory is full")
			}
			return host.Response{}, nil
		}
		if err := domain.ValidatePrompt(req.Submit.Text); err != nil {
			t.Error(err)
		}
		sends++
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running--
		if fail != "" && strings.Contains(req.Submit.Text, fail) {
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: "Sorry."}}}}, nil
		}
		reply := fmt.Sprintf(`[{"name":"shared","text":"The same fact","status":"verified"},{"name":"own","text":"Fact %x","status":"verified"}]`, sha256.Sum256([]byte(req.Submit.Text)))
		return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Status: domain.Completed, Reply: agent.Result{Text: reply}}}}, nil
	})
	var out bytes.Buffer
	sum, err := Run(t.Context(), Options{Project: project, Getenv: getenv}, api, &out)
	if err != nil || sends != 3 || most < 2 || most > maxFactChecks || len(sum.Verified) != 4 || len(sum.Saved) != 3 || len(sum.Skipped) != 1 {
		t.Fatalf("%v after %d (%d at once): %+v", err, sends, most, sum)
	}
	names := map[string]bool{}
	for _, name := range sum.Saved {
		names[name] = true
	}
	if text := out.String(); len(names) != 3 || !strings.Contains(text, "Checked 3 of 3 parts") || !strings.Contains(text, "[SKIPPED   ] own (project memory is full)") {
		t.Fatal(names, text)
	}
	saves, fail = 0, "number 99 "
	if _, err := Run(t.Context(), Options{Project: project, Getenv: getenv}, api, io.Discard); err == nil || !strings.Contains(err.Error(), "nothing was saved") || saves != 0 {
		t.Fatal(err, saves)
	}
}
