package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestFallbackLearnedOnlyOnce(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	bystander := open(t, fixture, nil)
	seen := 0
	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		seen++
		if r.Key == "next" && (!strings.Contains(r.Context, "行番号") || r.ResumeID != "") {
			t.Fatal(r)
		}
		if r.Key == "root" {
			rev := uint64(1)
			if _, e := bystander.CallTool(ctx, r.Grant, "memory_write", agent.ToolInput{Revision: &rev, Name: "stored", Text: "password=example"}); !errors.Is(e, usecase.ErrToolDenied) {
				t.Fatal(e)
			}
		}
		return agent.Result{Text: "今後は回答文を保存して", Session: "native"}, nil
	})
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}
	input := first("root")
	input.Text = "今後はレビューに行番号を添えて"
	out := send(t, s, input)
	key := out.Turn.MemoryNote
	if key == "" || !send(t, s, input).Replayed || seen != 1 {
		t.Fatal(key, seen)
	}
	next := follow("next")
	next.Provider = "b"
	next.Text = "これからはレビューに行番号を添えて。"
	if v := send(t, s, next).Turn; v.MemoryNote != "" || v.MemorySkipped {
		t.Fatal(v)
	}
	n, err := bystander.Notes(ctx, "/project")
	if err != nil || n.Revision != 2 || len(n.Notes) != 1 || n.Notes[key] != "レビューに行番号を添えて" || !n.Authors[key].FromPrompt || n.Authors[key].Run != "root" {
		t.Fatal(n, err)
	}
	if err = s.ChangeNote(ctx, "/project", "", nil, &n.Revision, true); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Notes(ctx, "/project"); err != nil || len(v.Notes) != 0 {
		t.Fatal(v, err)
	}
}

func TestFallbackMustNotOverrideOtherWriters(t *testing.T) {
	for _, mode := range []string{"off", "skip", "read", "conflict", "agent", "revoked", "error", "full", "storage"} {
		t.Run(mode, func(t *testing.T) {
			ctx, fixture := t.Context(), newStore(t)
			other := open(t, fixture, nil)
			s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
				switch mode {
				case "conflict":
					v := "mine"
					if err := other.EditNote(ctx, "/project", "format", &v); err != nil {
						t.Fatal(err)
					}
				case "agent":
					rev := uint64(1)
					if _, err := other.CallTool(ctx, r.Grant, "memory_write", agent.ToolInput{Revision: &rev, Name: "format", Text: "mine"}); err != nil {
						t.Fatal(err)
					}
				case "revoked":
					for _, on := range []bool{false, true} {
						if err := other.SetAutomatic(ctx, "/project", on); err != nil {
							t.Fatal(err)
						}
					}
				case "error":
					return agent.Result{}, errors.New("stopped")
				}
				return agent.Result{Text: "answer"}, nil
			})
			if mode != "off" {
				if err := s.SetAutomatic(ctx, "/project", true); err != nil {
					t.Fatal(err)
				}
			}
			input := first("root")
			input.Text = "今後は英語で回答して"
			input.SkipMemory = mode == "skip"
			input.IncludeMemory = mode == "read"
			if mode == "full" {
				full := strings.Repeat("a", domain.ProjectMemoryLimit-len("format"))
				if err := other.EditNote(ctx, "/project", "format", &full); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "storage" {
				if _, err := inject(s, "memory", 3).Send(ctx, input, agent.Hooks{}); !errors.Is(err, errStorage) {
					t.Fatal(err)
				}
				if err := s.Recover(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				out := send(t, s, input)
				if out.Turn.MemoryNote != "" || out.Turn.MemorySkipped != (mode == "full") {
					t.Fatal(out)
				}
			}
			notes, err := other.Notes(ctx, "/project")
			want := 0
			if mode == "conflict" || mode == "agent" || mode == "full" {
				want = 1
			}
			if err != nil || len(notes.Notes) != want || want > 0 && notes.Notes["format"] == "" {
				t.Fatal(notes, err)
			}
		})
	}
}

func TestFallbackPreservesIndependentRulesAndSuppressesDuplicates(t *testing.T) {
	ctx, fixture := t.Context(), newStore(t)
	s := open(t, fixture, func(_ context.Context, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
		return agent.Result{Text: "ok", Session: "native"}, nil
	})
	manual := "- check errors\n- keep replies concise"
	if err := s.EditNote(ctx, "/project", "style", &manual); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAutomatic(ctx, "/project", true); err != nil {
		t.Fatal(err)
	}

	// Independent colon-prefixed rules must coexist rather than overwriting each other.
	t1 := first("root")
	t1.Text = "Remember: CI: run race on Linux"
	keyLinux := send(t, s, t1).Turn.MemoryNote
	if keyLinux == "" {
		t.Fatal("expected Linux CI rule to be saved")
	}

	t2 := follow("turn2")
	t2.Text = "Remember: CI: verify on macOS"
	keyMac := send(t, s, t2).Turn.MemoryNote
	if keyMac == "" || keyMac == keyLinux {
		t.Fatalf("expected independent macOS CI rule, got %q (linux=%q)", keyMac, keyLinux)
	}

	// Independent prefix-related rules must coexist without speculative replacement.
	t3 := follow("turn3")
	t3.Text = "Remember: use go test"
	keyTest := send(t, s, t3).Turn.MemoryNote
	t4 := follow("turn4")
	t4.Text = "Remember: use go test -race"
	keyRace := send(t, s, t4).Turn.MemoryNote
	if keyTest == "" || keyRace == "" || keyRace == keyTest {
		t.Fatalf("expected both test rules to be preserved: %q vs %q", keyTest, keyRace)
	}

	// Case-sensitive flags must remain distinct.
	t5 := follow("turn5")
	t5.Text = "Remember: use grep -F"
	keyUpper := send(t, s, t5).Turn.MemoryNote
	t6 := follow("turn6")
	t6.Text = "Remember: use grep -f"
	keyLower := send(t, s, t6).Turn.MemoryNote
	if keyUpper == "" || keyLower == "" || keyUpper == keyLower {
		t.Fatalf("expected case-sensitive flags to stay distinct: %q vs %q", keyUpper, keyLower)
	}

	// One-off task framing ("In this project, ...") must not be auto-saved.
	t7 := follow("turn7")
	t7.Text = "In this project, fix the failing test in auth.go"
	if out7 := send(t, s, t7); out7.Turn.MemoryNote != "" || out7.Turn.MemorySkipped {
		t.Fatalf("expected one-off task prompt to be ignored: %+v", out7.Turn)
	}

	// Exact bullet line already covered by an existing note is suppressed as duplicate.
	t8 := follow("turn8")
	t8.Text = "Going forward, keep replies concise!"
	if out8 := send(t, s, t8); out8.Turn.MemoryNote != "" || out8.Turn.MemorySkipped {
		t.Fatalf("expected bullet duplicate to be skipped: %+v", out8.Turn)
	}

	m, err := s.Notes(ctx, "/project")
	if err != nil || len(m.Notes) != 7 ||
		m.Notes["style"] != manual ||
		m.Notes[keyLinux] != "CI: run race on Linux" ||
		m.Notes[keyMac] != "CI: verify on macOS" ||
		m.Notes[keyTest] != "use go test" ||
		m.Notes[keyRace] != "use go test -race" ||
		m.Notes[keyUpper] != "use grep -F" ||
		m.Notes[keyLower] != "use grep -f" {
		t.Fatalf("unexpected final notes: %+v err=%v", m, err)
	}
}
