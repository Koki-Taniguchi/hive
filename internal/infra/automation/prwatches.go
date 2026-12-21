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
	return s.StartWatchWithRepair(ctx, threadID, project, ref, selfAuthor, isSubagent, now, prwatch.Repair{})
}

// StartWatchWithRepair pins the responsible thread and branch explicitly.
func (s PRWatchStore) StartWatchWithRepair(ctx context.Context, threadID, project string, ref prwatch.PRRef, selfAuthor string, isSubagent bool, now time.Time, repair prwatch.Repair) (prwatch.Watch, error) {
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
		Repair:     repair,
		Revision:   1,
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
		if repair.Enabled() {
			for _, other := range doc.Watches {
				if other.Active && other.Ref.Key() == key && other.ThreadID != threadID && other.Repair.Enabled() {
					return errors.New("this pull request already has an active repair owner")
				}
			}
		}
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
				if repair.Enabled() && (!existing.Active || existing.Repair.Owner != repair.Owner || existing.Repair.Branch != repair.Branch) {
					existing.LastSnapshot, existing.SeenCommentIDs = nil, nil
					existing.Repair = repair
				} else if repair.Enabled() {
					if existing.Repair.Attempts > repair.Limit {
						return errors.New("attempt limit is below attempts already made")
					}
					existing.Repair.Limit = repair.Limit
				} else {
					existing.Repair = prwatch.Repair{}
				}
				existing.Revision++
				existing.Project = project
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
				w.Revision++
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
				if existing.Revision != w.Revision || !existing.Active {
					return errors.New("PR watch changed during polling")
				}
				w.Revision++
				if w.LastHeadSHA != "" {
					for j := range doc.Links {
						if doc.Links[j].Ref.Key() == w.Ref.Key() {
							doc.Links[j].LastReadSHA = w.LastHeadSHA
						}
					}
				}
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
	Checkout  CheckoutReader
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
		didWake, _, checkErr := m.checkOne(ctx, w.ID)
		err = errors.Join(err, checkErr)
		if didWake {
			woke++
		}
	}
	return checked, woke, err
}

// CheckWatch performs an immediate poll on a single watch by ID.
func (m *PRMonitor) CheckWatch(ctx context.Context, id string) (prwatch.Watch, []prwatch.Event, error) {
	_, events, err := m.checkOne(ctx, id)
	if err != nil {
		return prwatch.Watch{}, events, err
	}
	w, ok, err := m.Store.GetWatch(id)
	if !ok && err == nil {
		err = ErrNotFound
	}
	return w, events, err
}

// Manual checks and the daemon share a per-watch lease, never the global
// document lock while waiting on GitHub or a host. Reload after acquiring it.
func (m *PRMonitor) checkOne(ctx context.Context, id string) (sent bool, events []prwatch.Event, err error) {
	if !strings.HasPrefix(id, "prw_") || filepath.Base(id) != id {
		return false, nil, ErrNotFound
	}
	err = m.Store.store.Locked(ctx, "poll-"+id, func(private.Document) error {
		w, ok, readErr := m.Store.GetWatch(id)
		if readErr != nil {
			return readErr
		}
		if !ok {
			return ErrNotFound
		}
		if !w.Active {
			return nil
		}
		if err := w.Validate(); err != nil {
			return err
		}
		var pollErr error
		sent, events, pollErr = m.poll(ctx, w)
		return pollErr
	})
	return sent, events, err
}

func (m *PRMonitor) poll(ctx context.Context, w prwatch.Watch) (bool, []prwatch.Event, error) {
	now := m.now()
	if m.Inspector != nil {
		inactive, sub, err := m.Inspector.ThreadInactive(ctx, w.ThreadID)
		if err != nil {
			return false, nil, err
		}
		if inactive || sub {
			next, _, _, _ := prwatch.Evaluate(w, prwatch.Snapshot{}, true, now)
			return false, nil, m.Store.saveWatch(ctx, next)
		}
	}
	if m.Fetcher == nil {
		return false, nil, errors.New("PR monitoring requires a snapshot reader")
	}
	snap, err := m.Fetcher.FetchSnapshot(ctx, w.Project, w.Ref)
	if err == nil && snap.Ref.Key() != w.Ref.Key() {
		err = errors.New("PR reference changed during polling")
	}
	if err != nil {
		next, _, _ := prwatch.RecordReadFailure(w, now)
		return false, nil, errors.Join(err, m.Store.saveWatch(ctx, next))
	}
	next, events, _, _ := prwatch.Evaluate(w, snap, false, now)
	delivery := prwatch.PrepareDelivery(w, &next, events)
	// A blocked checkout or busy owner may become eligible later. Preserve
	// the previous baseline so the next poll can still deliver this feedback.
	deferRepair := func(reason string, cause error) (bool, []prwatch.Event, error) {
		w.LastCheckedAt, w.UpdatedAt, w.Repair.State = now, now, reason
		return false, events, errors.Join(cause, m.Store.saveWatch(ctx, w))
	}
	if w.Repair.Enabled() && snap.State == prwatch.StateOpen && (snap.HeadBranch != w.Repair.Branch || snap.HeadSHA == "" || snap.Incomplete) {
		return deferRepair("blocked", errors.New("PR branch or snapshot cannot be verified"))
	}
	if delivery.Repair {
		resolver, ok := m.Inspector.(RepairResolver)
		if !ok {
			return deferRepair("blocked", errors.New("PR repair requires an owner lookup"))
		}
		owner, err := resolver.RepairWorkspace(ctx, w.ThreadID, delivery.Thread)
		if err != nil {
			return deferRepair("blocked", err)
		}
		if owner.Busy {
			return deferRepair("waiting_for_owner", nil)
		}
		if err := CheckRepairCheckout(ctx, owner, snap, m.Checkout); err != nil {
			return deferRepair("blocked", err)
		}
	}
	if delivery.Thread != "" {
		if m.Dispatch == nil {
			return false, events, errors.New("PR monitoring requires a dispatcher")
		}
		current, ok, err := m.Store.GetWatch(w.ID)
		if err != nil {
			return false, events, err
		}
		if !ok || !current.Active || current.Revision != w.Revision {
			return false, nil, nil
		}
		// A stable request ID also covers a crash after acceptance and before
		// the watch was saved. The journal deduplicates identical submissions.
		_, err = m.Dispatch.Dispatch(ctx, DispatchRequest{
			ThreadID: delivery.Thread, Prompt: delivery.Prompt, Key: fmt.Sprintf("%s_%d", w.ID, w.Revision),
		})
		if err != nil {
			return false, events, err
		}
	}
	// The next comparison only needs IDs and check states, not review bodies.
	next.LastSnapshot.Comments = nil
	return delivery.Thread != "", events, m.Store.saveWatch(ctx, next)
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
