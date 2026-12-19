package main

import (
	"context"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

func TestPRToolAdapterEndToEnd(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	ctx := context.Background()
	ref, _ := prwatch.ParsePRURL("https://github.com/acme/hive/pull/77")
	client := &fakeSCMClient{
		createdRef: ref,
		snap: prwatch.Snapshot{
			Ref:     ref,
			State:   prwatch.StateOpen,
			HeadSHA: "head777",
			Title:   "MCP PR",
		},
	}
	adapter := prToolAdapter{home: home, client: client}

	// ReadPR records HEAD SHA and auto-links to thread.
	got, err := adapter.ReadPR(ctx, proj, "thr-mcp", ref.URL)
	if err != nil {
		t.Fatalf("ReadPR: %v", err)
	}
	if snap, ok := got.(prwatch.Snapshot); !ok || snap.HeadSHA != "head777" {
		t.Fatalf("unexpected ReadPR result: %#v", got)
	}
	store := automation.NewPRWatchStore(home)
	if sha, _ := store.LastReadSHA(ref); sha != "head777" {
		t.Fatalf("expected recorded LastReadSHA head777, got %q", sha)
	}
	links, _ := store.Links("thr-mcp")
	if len(links) != 1 || links[0].Ref.Number != 77 {
		t.Fatalf("expected auto-linked PR, got %+v", links)
	}

	// CreatePR auto-links created PR.
	if _, err := adapter.CreatePR(ctx, proj, "thr-create", agent.ToolInput{Title: "New PR", Body: "body"}); err != nil {
		t.Fatalf("CreatePR: %v", err)
	}
	if l2, _ := store.Links("thr-create"); len(l2) != 1 {
		t.Fatalf("expected auto-linked created PR, got %+v", l2)
	}

	// UpdatePR & CommentPR.
	if _, err := adapter.UpdatePR(ctx, proj, "thr-mcp", agent.ToolInput{PRURL: ref.URL, Title: "Updated"}); err != nil {
		t.Fatalf("UpdatePR: %v", err)
	}
	if _, err := adapter.CommentPR(ctx, proj, "thr-mcp", agent.ToolInput{PRURL: ref.URL, Body: "Nice"}); err != nil {
		t.Fatalf("CommentPR: %v", err)
	}
	if client.commented != "Nice" {
		t.Fatalf("expected comment Nice, got %q", client.commented)
	}

	// MergePR enforces SCM-10 stale-HEAD guard.
	if _, err := adapter.MergePR(ctx, proj, "thr-mcp", agent.ToolInput{PRURL: ref.URL, ExpectedHeadSHA: "old"}); !errors.Is(err, prwatch.ErrHeadMoved) {
		t.Fatalf("expected ErrHeadMoved, got %v", err)
	}
	if _, err := adapter.MergePR(ctx, proj, "thr-mcp", agent.ToolInput{PRURL: ref.URL, ExpectedHeadSHA: "head777", Method: "squash"}); err != nil {
		t.Fatalf("MergePR matching SHA: %v", err)
	}
	if !client.merged {
		t.Fatal("expected PR merge to succeed")
	}
}
