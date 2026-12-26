// Package workflows persists workflow definitions and step-by-step run state
// under <HIVE_HOME>/userdata/, executes agent/code/approval steps, and resumes
// interrupted runs on daemon restart (CFG-15, J-02).
package workflows

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/workflow"
)

const (
	definitionsFile = "workflows.json"
	runsFile        = "workflow_runs.json"
	maxSavedRuns    = 200
)

var ErrNotFound = errors.New("not found")

type definitionsDoc struct {
	Version     int                   `json:"version"`
	Definitions []workflow.Definition `json:"definitions"`
}

type runsDoc struct {
	Version int            `json:"version"`
	Runs    []workflow.Run `json:"runs"`
}

// Store persists workflow definitions and run history atomically via private.Store.
type Store struct {
	store private.Store
}

func NewStore(home string) Store {
	return Store{store: private.Store{Dir: filepath.Join(home, "userdata")}}
}

func (s Store) ListDefinitions() ([]workflow.Definition, error) {
	var doc definitionsDoc
	err := s.store.Read(definitionsFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := slices.Clone(doc.Definitions)
	slices.SortFunc(out, func(a, b workflow.Definition) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s Store) GetDefinition(id string) (workflow.Definition, bool, error) {
	defs, err := s.ListDefinitions()
	if err != nil {
		return workflow.Definition{}, false, err
	}
	for _, d := range defs {
		if d.ID == id {
			return d, true, nil
		}
	}
	return workflow.Definition{}, false, nil
}

func (s Store) SaveDefinition(ctx context.Context, def workflow.Definition, now time.Time) (workflow.Definition, error) {
	if strings.TrimSpace(def.ID) == "" {
		def.ID = randomID("wf")
	}
	if err := def.Validate(); err != nil {
		return workflow.Definition{}, err
	}
	if def.CreatedAt.IsZero() {
		def.CreatedAt = now
	}
	def.UpdatedAt = now
	err := s.store.Locked(ctx, definitionsFile, func(d private.Document) error {
		var doc definitionsDoc
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		for i, existing := range doc.Definitions {
			if existing.ID == def.ID {
				def.CreatedAt = existing.CreatedAt
				doc.Definitions[i] = def
				return d.Write(doc)
			}
		}
		doc.Definitions = append(doc.Definitions, def)
		return d.Write(doc)
	})
	return def, err
}

func (s Store) DeleteDefinition(ctx context.Context, id string) (bool, error) {
	deleted := false
	err := s.store.Locked(ctx, definitionsFile, func(d private.Document) error {
		var doc definitionsDoc
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, existing := range doc.Definitions {
			if existing.ID == id {
				doc.Definitions = slices.Delete(doc.Definitions, i, i+1)
				deleted = true
				return d.Write(doc)
			}
		}
		return nil
	})
	return deleted, err
}

func (s Store) ListRuns(workflowID string) ([]workflow.Run, error) {
	var doc runsDoc
	err := s.store.Read(runsFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []workflow.Run
	for _, r := range doc.Runs {
		if workflowID != "" && r.WorkflowID != workflowID {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b workflow.Run) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s Store) GetRun(runID string) (workflow.Run, bool, error) {
	runs, err := s.ListRuns("")
	if err != nil {
		return workflow.Run{}, false, err
	}
	for _, r := range runs {
		if r.ID == runID {
			return r, true, nil
		}
	}
	return workflow.Run{}, false, nil
}

func (s Store) SaveRun(ctx context.Context, run workflow.Run) error {
	return s.store.Locked(ctx, runsFile, func(d private.Document) error {
		var doc runsDoc
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		replaced := false
		for i, existing := range doc.Runs {
			if existing.ID == run.ID {
				doc.Runs[i] = run
				replaced = true
				break
			}
		}
		if !replaced {
			doc.Runs = append(doc.Runs, run)
			if len(doc.Runs) > maxSavedRuns {
				doc.Runs = doc.Runs[len(doc.Runs)-maxSavedRuns:]
			}
		}
		return d.Write(doc)
	})
}

// UpdateRun changes the stored run under the lock, so no other change is lost.
// It writes nothing when edit fails, and returns the run that is stored.
func (s Store) UpdateRun(ctx context.Context, runID string, edit func(workflow.Run) (workflow.Run, error)) (workflow.Run, error) {
	var run workflow.Run
	err := s.store.Locked(ctx, runsFile, func(d private.Document) error {
		var doc runsDoc
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		i := slices.IndexFunc(doc.Runs, func(r workflow.Run) bool { return r.ID == runID })
		if i < 0 {
			return ErrNotFound
		}
		run = doc.Runs[i]
		next, err := edit(run)
		if err != nil {
			return err
		}
		doc.Runs[i] = next
		if err := d.Write(doc); err != nil {
			return err
		}
		run = next
		return nil
	})
	return run, err
}

func (s Store) ActiveRunCount(workflowID string) (int, error) {
	runs, err := s.ListRuns(workflowID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range runs {
		switch r.Status {
		case workflow.RunPending, workflow.RunRunning, workflow.RunWaitingApproval, workflow.RunPaused:
			n++
		}
	}
	return n, nil
}

func randomID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(b[:]))
}
