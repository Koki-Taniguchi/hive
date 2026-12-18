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
			got, ok := v.(domain.Memory)
			if err != nil || !ok || got.Revision != 1 || got.Project != tc.scope || got.Notes["format"] != "body from "+tc.scope {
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
	for i, scope := range []string{"", "project"} {
		before := uint64(i)
		name := "format" + scope
		a := agent.ToolInput{Name: name, Text: "short", Scope: scope, Revision: &before}
		v, err := s.CallTool(ctx, g, "memory_write", a)
		if err != nil || !reflect.DeepEqual(v, map[string]any{"revision": uint64(i + 1)}) {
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
				a.Text = "private key"
			case "sensitive_name":
				a.Name = "password"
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
