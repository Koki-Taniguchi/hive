package usecase_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestMemoryReadSeparatesGlobalAndProjectData(t *testing.T) {
	s, g := toolService(t, policy.Tools{Enabled: true, Global: true, Project: true})
	ctx := t.Context()
	for _, scope := range []string{"/project", domain.GlobalMemory} {
		body := "body from " + scope
		if err := s.EditNote(ctx, scope, "format", &body); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ input, scope string }{{"", "/project"}, {"project", "/project"}, {"global", domain.GlobalMemory}} {
		for _, op := range []string{"memory_read", "memory_search"} {
			input := agent.ToolInput{Scope: tc.input}
			if op == "memory_read" {
				input.Name = "format"
			} else {
				input.Query = "body"
			}
			v, err := s.CallTool(ctx, g, op, input)
			got, ok := v.(usecase.MemoryView)
			wantLimit := domain.ProjectMemoryLimit
			if tc.scope == domain.GlobalMemory {
				wantLimit = domain.GlobalMemoryLimit
			}
			if err != nil || !ok || got.Revision != 1 || got.Limit != wantLimit || got.Notes["format"] != "body from "+tc.scope {
				t.Fatal(tc, op, v, err)
			}
		}
	}
	if v, err := s.CallTool(ctx, g, "memory_read", agent.ToolInput{Scope: "other"}); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatal(v, err)
	}
	if v, err := s.CallTool(ctx, g, "memory_read", agent.ToolInput{Name: "absent"}); v != nil || !errors.Is(err, domain.ErrNoteMissing) {
		t.Fatal(v, err)
	}
}

func TestMemoryToolReportsCommittedRevisionAndAuthor(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Project: true, Write: true})
	used := 0
	for i, scope := range []string{"", "project"} {
		before := uint64(i)
		name := "format" + scope
		used += len(name) + len("short")
		a := agent.ToolInput{Name: name, Text: "short", Scope: scope, Revision: &before}
		v, err := s.CallTool(ctx, g, "memory_write", a)
		if err != nil || !reflect.DeepEqual(v, usecase.MemoryReceipt{Revision: uint64(i + 1), Used: used, Limit: domain.ProjectMemoryLimit}) {
			t.Fatal(v, err)
		}
		if v, err := s.CallTool(ctx, g, "memory_write", a); v != nil || !errors.Is(err, domain.ErrMemoryChanged) {
			t.Fatal(v, err)
		}
		got, err := s.Notes(ctx, "/project")
		author := domain.Author{Thread: "root", Run: "current", Provider: "codex", At: time.Unix(7, 0).UTC()}
		if err != nil || got.Revision != uint64(i+1) || got.Notes[name] != "short" || got.Authors[name] != author {
			t.Fatal(got, err)
		}
	}
}

func TestInvalidMemoryWritesCannotAdvanceRevision(t *testing.T) {
	for _, kind := range []string{"denied", "wrong_project", "missing_revision", "global", "other", "sensitive_name", "sensitive_body"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			access := policy.Tools{Enabled: true, Global: true, Project: kind != "wrong_project", Write: kind != "denied"}
			s, g := toolService(t, access)
			a := agent.ToolInput{Name: "format", Text: "short", Revision: new(uint64)}
			switch kind {
			case "missing_revision":
				a.Revision = nil
			case "global", "other":
				a.Scope = kind
			case "sensitive_body":
				a.Text = "private key: 8f3a9c2d1e5b"
			case "sensitive_name":
				a.Name = "password=hunter2"
			}
			if v, err := s.CallTool(ctx, g, "memory_write", a); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
				t.Fatal(v, err)
			}
			for _, scope := range []string{"/project", domain.GlobalMemory} {
				if m, err := s.Notes(ctx, scope); err != nil || m.Revision != 0 {
					t.Fatal(m, err)
				}
			}
		})
	}
}

func TestMemoryWriteRechecksAutomaticGrantUnderTransaction(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Write: true, Project: true, AutoSince: 1})
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}
	running := *s
	running.Tx = &interleave{Runner: s.Tx, before: func() {
		if err := s.SetAutomatic(ctx, "/project", false); err != nil {
			t.Fatal(err)
		}
	}}
	in := agent.ToolInput{Name: "format", Text: "short", Revision: new(uint64(2))}
	if v, err := running.CallTool(ctx, g, "memory_write", in); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatal(v, err)
	}
	if m, err := s.Notes(ctx, "/project"); err != nil || m.AutoSince != 0 || m.Revision != 2 || len(m.Notes) != 0 {
		t.Fatal(m, err)
	}
}

func TestMemoryWriteConsolidateAndUndo(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Project: true, Write: true})

	// Seed a user-authored note plus two agent-authored notes.
	manual := "do not edit prod"
	if err := s.EditNote(ctx, "/project", "manual-rule", &manual); err != nil {
		t.Fatal(err)
	}
	rev := uint64(1)
	if _, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{Name: "pref-a", Text: "include line numbers", Revision: &rev}); err != nil {
		t.Fatal(err)
	}
	rev = 2
	if _, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{Name: "pref-b", Text: "check errors", Revision: &rev}); err != nil {
		t.Fatal(err)
	}

	// Consolidate both automated notes into one topic note atomically.
	rev = 3
	out, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name:     "review-rules",
		Text:     "include line numbers and check errors",
		Revision: &rev,
		Replaces: []string{"pref-a", "pref-b"},
	})
	wantUsed := len("manual-rule") + len(manual) + len("review-rules") + len("include line numbers and check errors")
	if err != nil || !reflect.DeepEqual(out, usecase.MemoryReceipt{Revision: 4, Used: wantUsed, Limit: domain.ProjectMemoryLimit}) {
		t.Fatal(out, err)
	}
	got, err := s.Notes(ctx, "/project")
	if err != nil || got.Revision != 4 || len(got.Notes) != 2 ||
		got.Notes["review-rules"] != "include line numbers and check errors" ||
		got.Notes["manual-rule"] != manual {
		t.Fatal(got, err)
	}

	// Single undo restores both retired notes and removes the new consolidated note.
	if err := s.ChangeNote(ctx, "/project", "", nil, &got.Revision, true); err != nil {
		t.Fatal(err)
	}
	restored, err := s.Notes(ctx, "/project")
	if err != nil || restored.Revision != 5 || len(restored.Notes) != 3 ||
		restored.Notes["pref-a"] != "include line numbers" ||
		restored.Notes["pref-b"] != "check errors" ||
		restored.Notes["manual-rule"] != manual ||
		restored.Authors["pref-a"].Provider != "codex" {
		t.Fatal(restored, err)
	}
}

func TestMemoryWriteConsolidateRejectsProtectedAndInvalidCases(t *testing.T) {
	ctx := t.Context()
	s, g := toolService(t, policy.Tools{Enabled: true, Project: true, Write: true})

	manual := "keep manual note"
	if err := s.EditNote(ctx, "/project", "manual-rule", &manual); err != nil {
		t.Fatal(err)
	}
	imported := "imported via EditNote"
	if err := s.EditNote(ctx, "/project", "claude-imported", &imported); err != nil {
		t.Fatal(err)
	}
	rev := uint64(2)
	if _, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{Name: "agent-note", Text: "old", Revision: &rev}); err != nil {
		t.Fatal(err)
	}
	rev = 3

	// Bypass checks for both manual and imported notes:
	// 1. Direct overwrite (attempting to overwrite body or flip author to agent).
	// 2. Consolidation target name overwriting the protected note while retiring an agent note.
	// 3. Direct removal via replaces.
	for _, protected := range []string{"manual-rule", "claude-imported"} {
		for _, tc := range []agent.ToolInput{
			{Name: protected, Text: "hijacked", Revision: &rev},
			{Name: protected, Text: "hijacked", Revision: &rev, Replaces: []string{"agent-note"}},
			{Name: "topic", Text: "merged", Revision: &rev, Replaces: []string{protected}},
		} {
			if v, err := s.CallTool(ctx, g, "memory_write", tc); v != nil || !errors.Is(err, usecase.ErrToolDenied) || !errors.Is(err, domain.ErrProtectedNote) {
				t.Fatalf("protected %s (%+v): got (%v, %v)", protected, tc, v, err)
			}
		}
	}
	// Missing replaced note returns ErrNoteMissing.
	if v, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name: "topic", Text: "merged", Revision: &rev, Replaces: []string{"absent"},
	}); v != nil || !errors.Is(err, domain.ErrNoteMissing) {
		t.Fatalf("missing replace: got (%v, %v)", v, err)
	}
	// Stale revision returns ErrMemoryChanged.
	stale := uint64(1)
	if v, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name: "topic", Text: "merged", Revision: &stale, Replaces: []string{"agent-note"},
	}); v != nil || !errors.Is(err, domain.ErrMemoryChanged) {
		t.Fatalf("stale replace: got (%v, %v)", v, err)
	}
	// Sensitive replaced name, self-replacement, and duplicate replaces return ErrToolDenied.
	for _, replaces := range [][]string{{"password=hunter2"}, {"topic"}, {"agent-note", "agent-note"}} {
		if v, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
			Name: "topic", Text: "merged", Revision: &rev, Replaces: replaces,
		}); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatalf("replaces=%v: got (%v, %v)", replaces, v, err)
		}
	}
	// Storage error during read in recordMemoryWrite propagates cleanly.
	if v, err := inject(s, "memory", 1).CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name: "topic", Text: "merged", Revision: &rev, Replaces: []string{"agent-note"},
	}); v != nil || !errors.Is(err, errStorage) {
		t.Fatalf("storage error: got (%v, %v)", v, err)
	}

	// Verify none of the failed attempts mutated memory, changed authors, or bumped revision.
	m, err := s.Notes(ctx, "/project")
	if err != nil || m.Revision != 3 || len(m.Notes) != 3 ||
		m.Notes["manual-rule"] != manual || m.Authors["manual-rule"].Automated() ||
		m.Notes["claude-imported"] != imported || m.Authors["claude-imported"].Automated() ||
		m.Notes["agent-note"] != "old" {
		t.Fatal(m, err)
	}

	// Explicit user edits still work on both manual and agent notes, and protect agent notes once user-edited.
	userEdited := "user took ownership"
	if err := s.EditNote(ctx, "/project", "agent-note", &userEdited); err != nil {
		t.Fatal(err)
	}
	rev = 4
	if v, err := s.CallTool(ctx, g, "memory_write", agent.ToolInput{
		Name: "agent-note", Text: "agent tries again", Revision: &rev,
	}); v != nil || !errors.Is(err, usecase.ErrToolDenied) || !errors.Is(err, domain.ErrProtectedNote) {
		t.Fatalf("user-edited note should reject agent write: got (%v, %v)", v, err)
	}
	if err := s.EditNote(ctx, "/project", "manual-rule", nil); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := s.Notes(ctx, "/project")
	if err != nil || afterDelete.Notes["agent-note"] != userEdited {
		t.Fatal(afterDelete, err)
	}
	if _, exists := afterDelete.Notes["manual-rule"]; exists {
		t.Fatal("explicit user delete did not remove manual note")
	}
}
