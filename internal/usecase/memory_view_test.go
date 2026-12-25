package usecase_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestCompactMemoryToolViewsAndWriteReceipt(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Project: true, Global: true, Write: true})

	// Empty project scope returns empty names map and omits read_only.
	emptyRes, err := s.CallTool(ctx, g, "memory_search", agent.ToolInput{})
	if err != nil {
		t.Fatal(err)
	}
	emptyJSON, err := json.Marshal(emptyRes)
	if err != nil {
		t.Fatal(err)
	}
	if string(emptyJSON) != `{"revision":0,"used":0,"limit":131072,"names":{}}` {
		t.Fatalf("unexpected empty search JSON: %s", emptyJSON)
	}

	// Seed manual (read-only) project note, manual global note, and agent-authored project note.
	manualBody := "レビューでは行番号を添える"
	if err := s.EditNote(ctx, "/project", "z-manual", &manualBody); err != nil {
		t.Fatal(err)
	}
	globalBody := "global rule"
	if err := s.EditNote(ctx, domain.GlobalMemory, "lang", &globalBody); err != nil {
		t.Fatal(err)
	}

	rev := uint64(1)
	written, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name:     "a-agent",
		Text:     "use go test",
		Revision: &rev,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantUsed := len("z-manual") + len(manualBody) + len("a-agent") + len("use go test")
	receipt, ok := written.(usecase.MemoryReceipt)
	if !ok || receipt != (usecase.MemoryReceipt{Revision: 2, Used: wantUsed, Limit: domain.ProjectMemoryLimit}) {
		t.Fatalf("unexpected write receipt: %#v", written)
	}
	receiptJSON, _ := json.Marshal(receipt)
	if strings.Contains(string(receiptJSON), "authors") || strings.Contains(string(receiptJSON), "project") {
		t.Fatalf("unexpected fields in receipt: %s", receiptJSON)
	}

	// Empty-query memory_search lists names -> body byte lengths, full scope used/limit, and sorted read_only.
	listRes, err := s.CallTool(ctx, g, "memory_search", agent.ToolInput{})
	if err != nil {
		t.Fatal(err)
	}
	listView, ok := listRes.(usecase.MemoryIndex)
	if !ok {
		t.Fatalf("expected MemoryIndex, got %T", listRes)
	}
	wantNames := map[string]int{"z-manual": len(manualBody), "a-agent": len("use go test")}
	if listView.Revision != 2 || listView.Used != wantUsed || listView.Limit != domain.ProjectMemoryLimit ||
		!maps.Equal(listView.Names, wantNames) || !slices.Equal(listView.ReadOnly, []string{"z-manual"}) {
		t.Fatalf("unexpected list view: %+v", listView)
	}
	listRaw, _ := json.Marshal(listView)
	for _, forbidden := range []string{`"authors"`, `"project"`, `"auto_since"`, `"notes"`, manualBody, "use go test"} {
		if strings.Contains(string(listRaw), forbidden) {
			t.Fatalf("empty memory_search leaked %q in %s", forbidden, listRaw)
		}
	}

	// Non-empty query matching only the agent note omits read_only while reporting whole-scope used/limit.
	agentHitRes, err := s.CallTool(ctx, g, "memory_search", agent.ToolInput{Query: "go test"})
	if err != nil {
		t.Fatal(err)
	}
	agentHit, ok := agentHitRes.(usecase.MemoryView)
	if !ok || agentHit.Revision != 2 || agentHit.Used != wantUsed || agentHit.Limit != domain.ProjectMemoryLimit ||
		!maps.Equal(agentHit.Notes, map[string]string{"a-agent": "use go test"}) || len(agentHit.ReadOnly) != 0 {
		t.Fatalf("unexpected filtered search view: %#v", agentHitRes)
	}
	agentHitRaw, _ := json.Marshal(agentHit)
	if strings.Contains(string(agentHitRaw), "read_only") || strings.Contains(string(agentHitRaw), "authors") || strings.Contains(string(agentHitRaw), "auto_since") {
		t.Fatalf("unexpected keys in filtered search: %s", agentHitRaw)
	}

	// Non-empty query matching 0 notes still emits "notes":{} and full-scope used/limit.
	noHitRes, err := s.CallTool(ctx, g, "memory_search", agent.ToolInput{Query: "no-match-xyz"})
	if err != nil {
		t.Fatal(err)
	}
	noHitRaw, _ := json.Marshal(noHitRes)
	if !strings.Contains(string(noHitRaw), `"notes":{}`) || strings.Contains(string(noHitRaw), "read_only") {
		t.Fatalf("unexpected zero-hit search JSON: %s", noHitRaw)
	}

	// memory_read of a manual note includes read_only; memory_read of an agent note omits it.
	readManual, err := s.CallTool(ctx, g, "memory_read", agent.ToolInput{Name: "z-manual"})
	if err != nil {
		t.Fatal(err)
	}
	mv, ok := readManual.(usecase.MemoryView)
	if !ok || mv.Revision != 2 || mv.Used != wantUsed || mv.Limit != domain.ProjectMemoryLimit ||
		!maps.Equal(mv.Notes, map[string]string{"z-manual": manualBody}) || !slices.Equal(mv.ReadOnly, []string{"z-manual"}) {
		t.Fatalf("unexpected manual memory_read view: %#v", readManual)
	}
	readAgent, err := s.CallTool(ctx, g, "memory_read", agent.ToolInput{Name: "a-agent"})
	if err != nil {
		t.Fatal(err)
	}
	av, ok := readAgent.(usecase.MemoryView)
	if !ok || len(av.ReadOnly) != 0 || av.Used != wantUsed || av.Limit != domain.ProjectMemoryLimit {
		t.Fatalf("unexpected agent memory_read view: %#v", readAgent)
	}

	// Global scope reports 8 KiB limit and lists user-authored notes in read_only.
	globalList, err := s.CallTool(ctx, g, "memory_search", agent.ToolInput{Scope: "global"})
	if err != nil {
		t.Fatal(err)
	}
	gl, ok := globalList.(usecase.MemoryIndex)
	if !ok || gl.Limit != domain.GlobalMemoryLimit || gl.Used != len("lang")+len(globalBody) ||
		!maps.Equal(gl.Names, map[string]int{"lang": len(globalBody)}) || !slices.Equal(gl.ReadOnly, []string{"lang"}) {
		t.Fatalf("unexpected global memory_search view: %#v", globalList)
	}

	// Consolidate with replaces updates used bytes accurately in the write receipt.
	rev = 2
	mergedRes, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name:     "tests",
		Text:     "go test",
		Revision: &rev,
		Replaces: []string{"a-agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantMergedUsed := len("z-manual") + len(manualBody) + len("tests") + len("go test")
	if got := mergedRes.(usecase.MemoryReceipt); got != (usecase.MemoryReceipt{Revision: 3, Used: wantMergedUsed, Limit: domain.ProjectMemoryLimit}) {
		t.Fatalf("unexpected consolidated receipt: %+v, want used=%d", got, wantMergedUsed)
	}

	// CLI/host API (Notes / ReadNotes) continues returning domain.Memory with authors.
	cliMem, err := s.Notes(ctx, "/project")
	if err != nil || cliMem.Project != "/project" || cliMem.Authors["tests"].Provider != "codex" {
		t.Fatalf("CLI Notes broken: %+v err=%v", cliMem, err)
	}
}

func TestMemoryWriteReturnsTypedValidationSensitiveAndFullErrors(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Project: true, Write: true})

	rev := uint64(0)
	secret := "sk-1234567890abcdef1234567890abcdef"
	for _, tc := range []struct {
		name  string
		input agent.ToolInput
	}{
		{"sensitive_text", agent.ToolInput{Name: "api", Text: "token=" + secret, Revision: &rev}},
		{"split_between_name_and_text", agent.ToolInput{Name: "DB_PASSWORD", Text: "hunter2", Revision: &rev}},
		{"sensitive_name", agent.ToolInput{Name: secret, Text: "remember", Revision: &rev}},
		{"sensitive_replace", agent.ToolInput{Name: "topic", Text: "clean", Revision: &rev, Replaces: []string{secret}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.CallTool(ctx, g, "memory_write", tc.input); !errors.Is(err, usecase.ErrToolDenied) || !errors.Is(err, domain.ErrSensitiveNote) {
				t.Fatalf("got %v, want ErrToolDenied + ErrSensitiveNote", err)
			} else if strings.Contains(err.Error(), secret) {
				t.Fatalf("error echoed secret: %v", err)
			}
		})
	}

	if _, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{Name: "bad\nname", Text: "ok", Revision: &rev}); !errors.Is(err, domain.ErrInvalidNoteName) {
		t.Fatalf("got %v, want ErrInvalidNoteName", err)
	}
	if _, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{Name: "good", Text: "   ", Revision: &rev}); !errors.Is(err, domain.ErrInvalidNoteBody) {
		t.Fatalf("got %v, want ErrInvalidNoteBody", err)
	}

	// Exceeding the 128 KiB project scope returns ErrMemoryFull with exact numbers.
	pad := strings.Repeat("a", domain.ProjectMemoryLimit-len("pad"))
	if err := s.EditNote(ctx, "/project", "pad", &pad); err != nil {
		t.Fatal(err)
	}
	rev = 1
	_, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{Name: "extra", Text: "boom", Revision: &rev})
	var mf domain.MemoryFullError
	if !errors.Is(err, domain.ErrMemoryFull) || !errors.As(err, &mf) ||
		mf.Bytes != domain.ProjectMemoryLimit+len("extra")+len("boom") || mf.ByteLimit != domain.ProjectMemoryLimit || mf.Notes != 2 || mf.NoteLimit != domain.MaxMemoryNotes {
		t.Fatalf("unexpected full error: %v (%+v)", err, mf)
	}
}

func TestBroadMemorySearchListsNamesInsteadOfBodies(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Project: true})
	// Two matches total exactly 32 KiB, names included. The other note never matches.
	first, second := strings.Repeat("k", 16<<10-1), strings.Repeat("k", 16<<10-1)
	other := "unrelated"
	for name, body := range map[string]string{"a": first, "b": second, "z": other} {
		if err := s.EditNote(ctx, "/project", name, &body); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.CallTool(ctx, g, "memory_search", agent.ToolInput{Query: "k"})
	if view, ok := got.(usecase.MemoryView); err != nil || !ok || !maps.Equal(view.Notes, map[string]string{"a": first, "b": second}) {
		t.Fatalf("matches at the ceiling must keep their bodies: %T %v", got, err)
	}
	second += "k"
	if err := s.EditNote(ctx, "/project", "b", &second); err != nil {
		t.Fatal(err)
	}
	got, err = s.CallTool(ctx, g, "memory_search", agent.ToolInput{Query: "k"})
	list, ok := got.(usecase.MemoryIndex)
	if err != nil || !ok || !maps.Equal(list.Names, map[string]int{"a": len(first), "b": len(second)}) || !slices.Equal(list.ReadOnly, []string{"a", "b"}) ||
		list.Revision != 4 || list.Used != len("abz")+len(first)+len(second)+len(other) || list.Limit != domain.ProjectMemoryLimit {
		t.Fatalf("matches over the ceiling must list names only: %T %v", got, err)
	}
	// A direct read still returns the whole body, even one over the ceiling.
	large := strings.Repeat("k", 32<<10+1)
	if err := s.EditNote(ctx, "/project", "b", &large); err != nil {
		t.Fatal(err)
	}
	got, err = s.CallTool(ctx, g, "memory_read", agent.ToolInput{Name: "b"})
	if view, ok := got.(usecase.MemoryView); err != nil || !ok || view.Notes["b"] != large {
		t.Fatalf("read must return the body: %T %v", got, err)
	}
}
