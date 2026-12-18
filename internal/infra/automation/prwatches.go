package automation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

const prWatchesFile = "pr_watches.json"

// PRLink associates a thread with a pull request across repositories (SCM-09).
type PRLink struct {
	ThreadID    string        `json:"thread_id"`
	Project     string        `json:"project"`
	Ref         prwatch.PRRef `json:"ref"`
	LastReadSHA string        `json:"last_read_sha,omitempty"`
	LinkedAt    time.Time     `json:"linked_at"`
}

type prWatchDocument struct {
	Version int             `json:"version"`
	Links   []PRLink        `json:"links,omitempty"`
	Watches []prwatch.Watch `json:"watches,omitempty"`
}

// PRSnapshotFetcher reads a pull request snapshot from the SCM host.
type PRSnapshotFetcher interface {
	FetchSnapshot(ctx context.Context, projectDir string, ref prwatch.PRRef) (prwatch.Snapshot, error)
}

// PRWatchStore persists thread-PR links (SCM-09), active/stopped PR watches
// (SCM-11), and last-read HEAD SHAs (SCM-10) under <HIVE_HOME>/userdata/.
type PRWatchStore struct {
	store private.Store
}

func NewPRWatchStore(home string) PRWatchStore {
	return PRWatchStore{store: private.Store{Dir: filepath.Join(home, "userdata")}}
}

func (s PRWatchStore) readDoc() (prWatchDocument, error) {
	var doc prWatchDocument
	err := s.store.Read(prWatchesFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return prWatchDocument{Version: 1}, nil
	}
	return doc, err
}

// Link associates a pull request with a thread (idempotent per thread + PR key).
func (s PRWatchStore) Link(ctx context.Context, threadID, project string, ref prwatch.PRRef, now time.Time) (PRLink, error) {
	if strings.TrimSpace(threadID) == "" {
		return PRLink{}, errors.New("thread ID is required")
	}
	if ref.Host == "" || ref.Owner == "" || ref.Repo == "" || ref.Number <= 0 {
		return PRLink{}, prwatch.ErrPRURL
	}
	link := PRLink{ThreadID: threadID, Project: project, Ref: ref, LinkedAt: now}
	err := s.store.Locked(ctx, prWatchesFile, func(d private.Document) error {
		var doc prWatchDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		key := ref.Key()
		for i, existing := range doc.Links {
			if existing.ThreadID == threadID && existing.Ref.Key() == key {
				link = existing
				doc.Links[i].Ref = ref
				return d.Write(doc)
			}
		}
		doc.Links = append(doc.Links, link)
		return d.Write(doc)
	})
	return link, err
}

// Unlink removes a pull request link from a thread.
func (s PRWatchStore) Unlink(ctx context.Context, threadID string, ref prwatch.PRRef) (bool, error) {
	removed := false
	key := ref.Key()
	err := s.store.Locked(ctx, prWatchesFile, func(d private.Document) error {
		var doc prWatchDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, existing := range doc.Links {
			if existing.ThreadID == threadID && existing.Ref.Key() == key {
				doc.Links = slices.Delete(doc.Links, i, i+1)
				removed = true
				return d.Write(doc)
			}
		}
		return nil
	})
	return removed, err
}

// Links returns all PRs linked to threadID (or all links if threadID is empty).
func (s PRWatchStore) Links(threadID string) ([]PRLink, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	var out []PRLink
	for _, l := range doc.Links {
		if threadID == "" || l.ThreadID == threadID {
			out = append(out, l)
		}
	}
	return out, nil
}

// RecordReadSHA records the last observed HEAD SHA for a PR (used by SCM-10 stale-HEAD guard).
func (s PRWatchStore) RecordReadSHA(ctx context.Context, ref prwatch.PRRef, headSHA string) error {
	if strings.TrimSpace(headSHA) == "" {
		return nil
	}
	key := ref.Key()
	return s.store.Locked(ctx, prWatchesFile, func(d private.Document) error {
		var doc prWatchDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		updated := false
		for i := range doc.Links {
			if doc.Links[i].Ref.Key() == key {
				doc.Links[i].LastReadSHA = headSHA
				updated = true
			}
		}
		for i := range doc.Watches {
			if doc.Watches[i].Ref.Key() == key {
				doc.Watches[i].LastHeadSHA = headSHA
				updated = true
			}
		}
		if !updated {
			doc.Links = append(doc.Links, PRLink{Ref: ref, LastReadSHA: headSHA, LinkedAt: time.Now().UTC()})
		}
		return d.Write(doc)
	})
}

// LastReadSHA returns the last observed HEAD SHA for a PR, if known.
func (s PRWatchStore) LastReadSHA(ref prwatch.PRRef) (string, error) {
	doc, err := s.readDoc()
	if err != nil {
		return "", err
	}
	key := ref.Key()
	for _, w := range doc.Watches {
		if w.Ref.Key() == key && w.LastHeadSHA != "" {
			return w.LastHeadSHA, nil
		}
	}
	for _, l := range doc.Links {
		if l.Ref.Key() == key && l.LastReadSHA != "" {
			return l.LastReadSHA, nil
		}
	}
	return "", nil
}

// StartWatch registers (or reactivates) PR monitoring for a thread (SCM-11, SUB-06).
func (s PRWatchStore) StartWatch(ctx context.Context, threadID, project string, ref prwatch.PRRef, selfAuthor string, isSubagent bool, now time.Time) (prwatch.Watch, error) {
	if err := prwatch.CanWatch(isSubagent); err != nil {
		return prwatch.Watch{}, err
	}
	watch := prwatch.Watch{
		ID:         newID("prw"),
		ThreadID:   threadID,
		Project:    project,
		Ref:        ref,
		Active:     true,
		SelfAuthor: selfAuthor,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := watch.Validate(); err != nil {
		return prwatch.Watch{}, err
	}
	err := s.store.Locked(ctx, prWatchesFile, func(d private.Document) error {
		var doc prWatchDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		key := ref.Key()
		// Auto-link PR to the thread (SCM-09).
		linked := false
		for _, l := range doc.Links {
			if l.ThreadID == threadID && l.Ref.Key() == key {
				linked = true
				break
			}
		}
		if !linked {
			doc.Links = append(doc.Links, PRLink{ThreadID: threadID, Project: project, Ref: ref, LinkedAt: now})
		}
		for i, existing := range doc.Watches {
			if existing.ThreadID == threadID && existing.Ref.Key() == key {
				existing.Active = true
				existing.StopReason = ""
				existing.ReadFailures = 0
				existing.CommentOnlyWakes = 0
				if selfAuthor != "" {
					existing.SelfAuthor = selfAuthor
				}
				existing.UpdatedAt = now
				doc.Watches[i] = existing
				watch = existing
				return d.Write(doc)
			}
		}
		doc.Watches = append(doc.Watches, watch)
		return d.Write(doc)
	})
	return watch, err
}

// StopWatch deactivates a PR watch by ID or PR key.
func (s PRWatchStore) StopWatch(ctx context.Context, idOrKey, reason string, now time.Time) (prwatch.Watch, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "stopped"
	}
	var updated prwatch.Watch
	err := s.store.Locked(ctx, prWatchesFile, func(d private.Document) error {
		var doc prWatchDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return ErrNotFound
			}
			return err
		}
		targetKey := strings.ToLower(strings.TrimSpace(idOrKey))
		if parsed, err := prwatch.ParsePRURL(idOrKey); err == nil {
			targetKey = parsed.Key()
		}
		for i, w := range doc.Watches {
			if w.ID == idOrKey || w.Ref.Key() == targetKey {
				w.Active = false
				w.StopReason = reason
				w.UpdatedAt = now
				doc.Watches[i] = w
				updated = w
				return d.Write(doc)
			}
		}
		return ErrNotFound
	})
	return updated, err
}

func (s PRWatchStore) ListWatches(activeOnly bool) ([]prwatch.Watch, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	var out []prwatch.Watch
	for _, w := range doc.Watches {
		if activeOnly && !w.Active {
			continue
		}
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b prwatch.Watch) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s PRWatchStore) GetWatch(id string) (prwatch.Watch, bool, error) {
	doc, err := s.readDoc()
	if err != nil {
		return prwatch.Watch{}, false, err
	}
	for _, w := range doc.Watches {
		if w.ID == id {
			return w, true, nil
		}
	}
	return prwatch.Watch{}, false, nil
}

func (s PRWatchStore) saveWatch(ctx context.Context, w prwatch.Watch) error {
	return s.store.Locked(ctx, prWatchesFile, func(d private.Document) error {
		var doc prWatchDocument
		if err := d.Read(&doc); err != nil {
			return err
		}
		for i, existing := range doc.Watches {
			if existing.ID == w.ID {
				doc.Watches[i] = w
				return d.Write(doc)
			}
		}
		return ErrNotFound
	})
}

// PRMonitor polls active PR watches every 2 minutes (SCM-11) and wakes threads
// when checks fail, required checks pass, reviews/comments arrive, conflicts
// appear, merge queue ejects, or the PR merges/closes.
type PRMonitor struct {
	Store     PRWatchStore
	Fetcher   PRSnapshotFetcher
	Dispatch  Dispatcher
	Inspector ThreadInspector
	Interval  time.Duration
	Now       func() time.Time
}

func (m *PRMonitor) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now().UTC()
}

// PollOnce checks all active PR watches once and wakes threads on trigger events.
func (m *PRMonitor) PollOnce(ctx context.Context) (checked int, woke int, err error) {
	watches, err := m.Store.ListWatches(true)
	if err != nil {
		return 0, 0, err
	}
	for _, w := range watches {
		if ctx.Err() != nil {
			return checked, woke, ctx.Err()
		}
		checked++
		didWake, _ := m.checkOne(ctx, w)
		if didWake {
			woke++
		}
	}
	return checked, woke, nil
}

// CheckWatch performs an immediate poll on a single watch by ID.
func (m *PRMonitor) CheckWatch(ctx context.Context, id string) (prwatch.Watch, []prwatch.Event, error) {
	w, ok, err := m.Store.GetWatch(id)
	if err != nil {
		return prwatch.Watch{}, nil, err
	}
	if !ok {
		return prwatch.Watch{}, nil, ErrNotFound
	}
	_, events := m.checkOne(ctx, w)
	updated, _, _ := m.Store.GetWatch(id)
	return updated, events, nil
}

func (m *PRMonitor) checkOne(ctx context.Context, w prwatch.Watch) (bool, []prwatch.Event) {
	now := m.now()
	inactive := false
	if m.Inspector != nil {
		inact, isSub, err := m.Inspector.ThreadInactive(ctx, w.ThreadID)
		if err == nil && (inact || isSub) {
			inactive = true
		}
	}
	if inactive {
		next, _, _, _ := prwatch.Evaluate(w, prwatch.Snapshot{}, true, now)
		_ = m.Store.saveWatch(ctx, next)
		return false, nil
	}
	if m.Fetcher == nil {
		return false, nil
	}
	snap, err := m.Fetcher.FetchSnapshot(ctx, w.Project, w.Ref)
	if err != nil {
		next, _, _ := prwatch.RecordReadFailure(w, now)
		_ = m.Store.saveWatch(ctx, next)
		return false, nil
	}
	next, events, wake, _ := prwatch.Evaluate(w, snap, false, now)
	_ = m.Store.saveWatch(ctx, next)
	if snap.HeadSHA != "" {
		_ = m.Store.RecordReadSHA(ctx, w.Ref, snap.HeadSHA)
	}
	if !wake || len(events) == 0 || m.Dispatch == nil {
		return false, events
	}
	prompt := prwatch.FormatWakePrompt(w.Ref, events)
	_, dispatchErr := m.Dispatch.Dispatch(ctx, DispatchRequest{
		ThreadID:    w.ThreadID,
		SteerIfBusy: false,
		Project:     w.Project,
		Prompt:      prompt,
		Key:         fmt.Sprintf("prw_%s_%d", w.ID, now.UnixNano()),
	})
	return dispatchErr == nil, events
}

// Start runs the 2-minute PR monitor polling loop until ctx is cancelled.
func (m *PRMonitor) Start(ctx context.Context) {
	interval := m.Interval
	if interval <= 0 {
		interval = prwatch.DefaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _, _ = m.PollOnce(ctx)
		}
	}
}
