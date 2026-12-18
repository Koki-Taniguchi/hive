package usecase_test

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/transcript"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type importSourceStub struct {
	project, provider, id string
	selectMessages        func(transcript.Cursor) (transcript.Selection, error)
}

func (s importSourceStub) Directory() string { return s.project }
func (s importSourceStub) Provider() string  { return s.provider }
func (s importSourceStub) Opening() string   { return "opening" }
func (s importSourceStub) Key(string) string { return s.id }
func (s importSourceStub) Select(prev transcript.Cursor) (transcript.Selection, error) {
	return s.selectMessages(prev)
}

func TestImportRejectsInvalidMetadataBeforeResolution(t *testing.T) {
	for _, src := range []importSourceStub{{project: "/p", provider: "unsupported"}, {project: "relative", provider: "pi"}} {
		if _, err := new(usecase.Service).Import(t.Context(), src.project, src, false); err == nil {
			t.Fatal(src)
		}
	}
}

func TestImportStopsOnProfileOrSelectionFailure(t *testing.T) {
	for _, stage := range []string{"profile", "ordinary", "fork", "id", "digest"} {
		t.Run(stage, func(t *testing.T) {
			s := open(t, newStore(t), nil)
			s.Tx = &interleave{Runner: s.Tx, before: func() { t.Fatal("unexpected write") }}
			s.Agents = registryFunc(func(p, m string) (agent.Connection, error) {
				if p != "codex" || m != "" {
					t.Fatal(p, m)
				}
				if stage == "profile" {
					return agent.Connection{}, errStorage
				}
				return agent.Connection{}, nil
			})
			src := importSourceStub{project: "/repo", provider: "codex", id: "source", selectMessages: func(prev transcript.Cursor) (transcript.Selection, error) {
				if stage == "profile" || stage == "id" {
					t.Fatal("unexpected selection")
				}
				if stage == "digest" {
					return transcript.Selection{Cursor: transcript.Cursor{Digest: "short"}}, nil
				}
				return transcript.Selection{}, transcript.ErrSize
			}}
			want := transcript.ErrSize
			switch stage {
			case "id":
				src.id = "invalid/id"
				want = transcript.ErrFormat
			case "profile":
				want = errStorage
			case "digest":
				want = transcript.ErrFormat
			}
			got, err := s.Import(t.Context(), src.project, src, stage == "fork" || stage == "digest")
			if !errors.Is(err, want) || got != (usecase.ImportResult{}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestForkNeedsExactlyOneFullKeyPrefix(t *testing.T) {
	const key = "0000000000000001"
	for _, digest := range []string{key[:15], key, key + "a"} {
		t.Run(digest, func(t *testing.T) {
			s := open(t, newStore(t), nil)
			src := importSourceStub{project: "/project", provider: "codex", id: "origin", selectMessages: func(transcript.Cursor) (transcript.Selection, error) {
				return transcript.Selection{Cursor: transcript.Cursor{Digest: digest}}, nil
			}}
			got, err := s.Import(t.Context(), src.project, src, true)
			if digest == key[:15] {
				if !errors.Is(err, transcript.ErrFormat) || got != (usecase.ImportResult{}) {
					t.Fatal(got, err)
				}
			} else if err != nil || got != (usecase.ImportResult{Thread: "origin-" + key}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestImportForkSelectsOnceAndBindsTheReceiptToContent(t *testing.T) {
	s := open(t, newStore(t), nil)
	ctx := t.Context()
	full := imported(t, "hello", "!answer", "again")
	selected, err := full.Select(transcript.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	src := importSourceStub{project: "/project", provider: "codex", id: "origin", selectMessages: func(prev transcript.Cursor) (transcript.Selection, error) {
		calls++
		if prev != (transcript.Cursor{}) {
			t.Fatal(prev)
		}
		return selected, nil
	}}
	id := "origin-" + selected.Cursor.Digest[:16]
	result, err := s.Import(ctx, src.project, src, true)
	if err != nil || calls != 1 || result.Thread != id || result.Added != 3 {
		t.Fatal(result, calls, err)
	}
	got, err := s.Context(ctx, id)
	if err != nil || len(got.Turns) != 2 || got.Thread.Title != "opening" {
		t.Fatal(got, err)
	}
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		for i, key := range []string{id, id + "-1"} {
			turn := got.Turns[i]
			if turn.Key != key || turn.At.Memory != 0 || turn.At.Head != uint64(i) {
				t.Fatal(turn)
			}
			rec, found, err := s.Receipts.Receipt(ctx, r, key)
			want := domain.Receipt{Key: key, Thread: id, Fingerprint: "import:" + selected.Cursor.Digest}
			if err != nil || !found || rec != want {
				t.Fatal(rec, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
