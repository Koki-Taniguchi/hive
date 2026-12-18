package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/infra/scm"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

type fakeSCMClient struct {
	snap       prwatch.Snapshot
	current    string
	merged     bool
	commented  string
	createdRef prwatch.PRRef
}

func (f *fakeSCMClient) FetchSnapshot(context.Context, string, prwatch.PRRef) (prwatch.Snapshot, error) {
	return f.snap, nil
}
func (f *fakeSCMClient) CurrentUser(context.Context, string) string { return f.current }
func (f *fakeSCMClient) DetectBranchPR(context.Context, string) (prwatch.PRRef, error) {
	return f.snap.Ref, nil
}
func (f *fakeSCMClient) CreatePR(context.Context, string, scm.CreateRequest) (prwatch.PRRef, error) {
	return f.createdRef, nil
}
func (f *fakeSCMClient) UpdatePR(context.Context, string, prwatch.PRRef, scm.UpdateRequest) error {
	return nil
}
func (f *fakeSCMClient) CommentPR(_ context.Context, _ string, _ prwatch.PRRef, body string) error {
	f.commented = body
	return nil
}
func (f *fakeSCMClient) MergePR(_ context.Context, _ string, _ prwatch.PRRef, req scm.MergeRequest) error {
	if err := prwatch.CheckMergeHead(req.ExpectedHeadSHA, f.snap.HeadSHA); err != nil {
		return err
	}
	f.merged = true
	return nil
}

func TestManagePRsCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	ctx := context.Background()
	ref, _ := prwatch.ParsePRURL("https://github.com/acme/hive/pull/42")
	client := &fakeSCMClient{
		current:    "tani",
		createdRef: ref,
		snap: prwatch.Snapshot{
			Ref:        ref,
			State:      prwatch.StateOpen,
			HeadSHA:    "sha1111",
			BaseBranch: "main",
			HeadBranch: "feat/stage4",
			Title:      "Stage 4",
			Mergeable:  true,
		},
	}
	stub := &stubHost{reply: "Ack"}

	var out bytes.Buffer
	if err := managePRs(ctx, home, []string{"watch", ref.URL, "--thread", "thr-1", "--project", proj}, stub, client, &out); err != nil {
		t.Fatalf("watch failed: %v", err)
	}
	if !strings.Contains(out.String(), "Watching https://github.com/acme/hive/pull/42") {
		t.Fatalf("unexpected watch output: %q", out.String())
	}

	// Read PR status records HEAD SHA.
	out.Reset()
	if err := managePRs(ctx, home, []string{"status", ref.URL}, stub, client, &out); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	if !strings.Contains(out.String(), "sha1111") {
		t.Fatalf("expected HEAD sha in status output: %q", out.String())
	}

	// Merge rejects if HEAD moved since last read!
	client.snap.HeadSHA = "sha2222"
	if err := managePRs(ctx, home, []string{"merge", ref.URL}, stub, client, &out); !errors.Is(err, prwatch.ErrHeadMoved) {
		t.Fatalf("expected ErrHeadMoved on moved HEAD, got %v", err)
	}

	// Merge succeeds with matching HEAD SHA.
	out.Reset()
	if err := managePRs(ctx, home, []string{"merge", ref.URL, "--head-sha", "sha2222"}, stub, client, &out); err != nil {
		t.Fatalf("merge failed: %v", err)
	}
	if !client.merged {
		t.Fatal("expected merge to execute")
	}

	// Comment works.
	out.Reset()
	if err := managePRs(ctx, home, []string{"comment", ref.URL, "--body", "LGTM"}, stub, client, &out); err != nil {
		t.Fatalf("comment failed: %v", err)
	}
	if client.commented != "LGTM" {
		t.Fatalf("expected LGTM comment, got %q", client.commented)
	}

	// Unwatch works.
	out.Reset()
	if err := managePRs(ctx, home, []string{"unwatch", ref.URL}, stub, client, &out); err != nil {
		t.Fatalf("unwatch failed: %v", err)
	}
}
