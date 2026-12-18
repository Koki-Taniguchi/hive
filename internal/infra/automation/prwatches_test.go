package automation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

type fakePRFetcher struct {
	snap prwatch.Snapshot
	err  error
}

func (f *fakePRFetcher) FetchSnapshot(context.Context, string, prwatch.PRRef) (prwatch.Snapshot, error) {
	return f.snap, f.err
}

type fakeInspector struct {
	inactive   bool
	isSubagent bool
}

func (f fakeInspector) ThreadInactive(context.Context, string) (bool, bool, error) {
	return f.inactive, f.isSubagent, nil
}

func TestPRWatchStoreAndMonitor(t *testing.T) {
	home := t.TempDir()
	store := NewPRWatchStore(home)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	ref, err := prwatch.ParsePRURL("https://github.com/acme/hive/pull/42")
	if err != nil {
		t.Fatal(err)
	}

	// SUB-06: Subagents cannot watch PRs.
	if _, err := store.StartWatch(context.Background(), "sub-1", "/work/hive", ref, "me", true, now); !errors.Is(err, prwatch.ErrSubagent) {
		t.Fatalf("expected ErrSubagent, got %v", err)
	}

	// Start watch also auto-links PR to thread.
	watch, err := store.StartWatch(context.Background(), "thr-1", "/work/hive", ref, "me", false, now)
	if err != nil || !watch.Active {
		t.Fatalf("StartWatch failed: %+v err=%v", watch, err)
	}
	links, err := store.Links("thr-1")
	if err != nil || len(links) != 1 || links[0].Ref.Number != 42 {
		t.Fatalf("expected auto-linked PR, got %+v err=%v", links, err)
	}

	fetcher := &fakePRFetcher{
		snap: prwatch.Snapshot{
			Ref:     ref,
			State:   prwatch.StateOpen,
			HeadSHA: "sha-1",
			Checks:  []prwatch.Check{{Name: "test", State: prwatch.CheckPending, Required: true}},
		},
	}
	disp := &fakeDispatcher{res: DispatchResult{ThreadID: "thr-1", Reply: "Fixing"}}
	mon := &PRMonitor{
		Store:     store,
		Fetcher:   fetcher,
		Dispatch:  disp,
		Inspector: fakeInspector{},
		Now:       func() time.Time { return now },
	}

	// First poll establishes baseline without waking.
	checked, woke, err := mon.PollOnce(context.Background())
	if err != nil || checked != 1 || woke != 0 {
		t.Fatalf("baseline poll = (%d, %d, %v), want (1, 0, nil)", checked, woke, err)
	}
	if sha, _ := store.LastReadSHA(ref); sha != "sha-1" {
		t.Fatalf("expected recorded LastReadSHA sha-1, got %q", sha)
	}

	// Second poll: check fails + reviewer comments -> wakes thread with sanitized prompt!
	now = now.Add(2 * time.Minute)
	fetcher.snap = prwatch.Snapshot{
		Ref:     ref,
		State:   prwatch.StateOpen,
		HeadSHA: "sha-1",
		Checks:  []prwatch.Check{{Name: "test", State: prwatch.CheckFailure, Required: true}},
		Comments: []prwatch.Comment{
			{ID: "c-1", Author: "reviewer", Body: "/dangerous fix this"},
		},
	}
	checked, woke, err = mon.PollOnce(context.Background())
	if err != nil || checked != 1 || woke != 1 {
		t.Fatalf("trigger poll = (%d, %d, %v), want (1, 1, nil)", checked, woke, err)
	}
	if len(disp.reqs) != 1 || !strings.Contains(disp.reqs[0].Prompt, "<pr_data>") {
		t.Fatalf("expected sanitized wake prompt, got %+v", disp.reqs)
	}

	// Third poll: PR merges -> wakes and auto-stops watch!
	now = now.Add(2 * time.Minute)
	fetcher.snap = prwatch.Snapshot{
		Ref:     ref,
		State:   prwatch.StateMerged,
		HeadSHA: "sha-1",
	}
	checked, woke, err = mon.PollOnce(context.Background())
	if err != nil || checked != 1 || woke != 1 {
		t.Fatalf("merged poll = (%d, %d, %v), want (1, 1, nil)", checked, woke, err)
	}
	after, ok, err := store.GetWatch(watch.ID)
	if err != nil || !ok || after.Active || after.StopReason != "merged" {
		t.Fatalf("expected watch auto-stopped as merged: %+v ok=%v err=%v", after, ok, err)
	}
}
