package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type recordedNotes struct {
	memory        domain.Memory
	reads, writes int
}

func (s *recordedNotes) Memory(context.Context, tx.ReadOnlyTx, string) (domain.Memory, error) {
	s.reads++
	return s.memory, nil
}
func (s *recordedNotes) SaveMemory(_ context.Context, _ tx.WritableTx, v domain.Memory) error {
	s.writes++
	s.memory = v
	return nil
}

func TestAutomaticPreferenceChecksBeforeStorage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
	}{
		{"scratch", 0}, {"manual", 0}, {"implicit", 0}, {"disabled", 0}, {"command", 0},
		{"interrupted", 0}, {"generation", 1}, {"revision", 1}, {"store", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th := domain.Thread{ID: "root", Project: "/project"}
			at := th.Anchor(policy.Target{Provider: "pi"}, 7)
			at.Tools = policy.Tools{Enabled: true, Project: true, Write: true, AutoSince: 2}
			v := domain.Turn{Key: "run", At: at, Prompt: "今後は簡潔に回答して", Status: domain.Completed}
			notes := &recordedNotes{memory: domain.Memory{Project: th.Project, Revision: 7, AutoSince: 2}}
			switch tc.name {
			case "scratch":
				th.Workspace.Scratch = true
			case "manual":
				v.At.Tools.AutoSince = 0
			case "implicit":
				v.Prompt = "どんな使い方がある?"
			case "command":
				v.Prompt, v.RanShell = "!echo 今後は簡潔に回答して", true
			case "disabled":
				v.At.Tools.Write = false
			case "interrupted":
				v.Status = domain.Interrupted
			case "generation":
				notes.memory.AutoSince = 5
			case "revision":
				notes.memory.Revision++
			}
			s := Service{Memories: notes}
			if err := s.rememberPreference(t.Context(), tx.Writable{}, th, &v); err != nil {
				t.Fatal(err)
			}
			if notes.reads != tc.reads || v.MemorySkipped {
				t.Fatal(notes, v)
			}
			if tc.name == "store" {
				if v.MemoryNote == "" || notes.writes != 1 || notes.memory.Revision != 8 || notes.memory.Notes[v.MemoryNote] != "簡潔に回答して" {
					t.Fatal(v, notes)
				}
			} else if notes.writes != 0 || v.MemoryNote != "" {
				t.Fatal(v, notes)
			}
		})
	}
}

func TestMissingNoteIsNotWrittenBackToTheRepository(t *testing.T) {
	notes := new(recordedNotes)
	s := Service{Memories: notes, Now: func() time.Time { return time.Unix(7, 0) }}
	err := s.recordNote(t.Context(), tx.Writable{}, "/project", "absent", nil, nil, false, domain.Author{})
	if !errors.Is(err, domain.ErrNoteMissing) || notes.reads != 1 || notes.writes != 0 {
		t.Fatal(notes, err)
	}
}
