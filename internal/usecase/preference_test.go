package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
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
				full := strings.Repeat("a", 8186)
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
