package scm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

func TestGitHubFetchSnapshotAndMergeGuard(t *testing.T) {
	ref, err := prwatch.ParsePRURL("https://github.com/acme/hive/pull/42")
	if err != nil {
		t.Fatal(err)
	}
	sampleJSON := `{
		"url": "https://github.com/acme/hive/pull/42",
		"state": "OPEN",
		"title": "Add Stage 4 automation",
		"isDraft": false,
		"headRefOid": "abc1234",
		"baseRefName": "main",
		"headRefName": "feat/stage4",
		"mergeable": "MERGEABLE",
		"mergeStateStatus": "CLEAN",
		"statusCheckRollup": [
			{"name": "unit-tests", "status": "COMPLETED", "conclusion": "SUCCESS", "detailsUrl": "https://ci/1"},
			{"name": "lint", "status": "COMPLETED", "conclusion": "FAILURE", "detailsUrl": "https://ci/2"}
		],
		"comments": [
			{"id": "c1", "author": {"login": "alice"}, "body": "Looks good!", "createdAt": "2026-12-18T10:00:00Z"}
		],
		"reviews": [
			{"id": "r1", "author": {"login": "bob"}, "body": "Fix lint", "state": "CHANGES_REQUESTED", "submittedAt": "2026-12-18T10:05:00Z"}
		],
		"mergeQueueEntry": {"state": "QUEUED"}
	}`

	var calls [][]string
	gh := GitHub{
		Now: func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) },
		Run: func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
				return []byte(sampleJSON), nil
			}
			if len(args) >= 2 && args[0] == "pr" && args[1] == "create" {
				return []byte("https://github.com/acme/hive/pull/99\n"), nil
			}
			return []byte("ok\n"), nil
		},
	}

	snap, err := gh.FetchSnapshot(context.Background(), "/work/hive", ref)
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	if snap.HeadSHA != "abc1234" || snap.State != prwatch.StateOpen || !snap.Mergeable || snap.HasConflicts {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if len(snap.Checks) != 2 || snap.Checks[0].State != prwatch.CheckSuccess || snap.Checks[1].State != prwatch.CheckFailure {
		t.Fatalf("unexpected checks: %+v", snap.Checks)
	}
	if len(snap.Comments) != 2 || !snap.Comments[1].IsReview || snap.MergeQueue != prwatch.MergeQueueQueued {
		t.Fatalf("unexpected comments/queue: %+v %v", snap.Comments, snap.MergeQueue)
	}

	// SCM-10: Reject merge when HEAD SHA moved since last read.
	err = gh.MergePR(context.Background(), "/work/hive", ref, MergeRequest{ExpectedHeadSHA: "stale000"})
	if !errors.Is(err, prwatch.ErrHeadMoved) {
		t.Fatalf("expected ErrHeadMoved, got %v", err)
	}

	// Matching HEAD SHA proceeds to gh pr merge --squash --match-head-commit abc1234.
	if err := gh.MergePR(context.Background(), "/work/hive", ref, MergeRequest{ExpectedHeadSHA: "abc1234", DeleteBranch: true}); err != nil {
		t.Fatalf("MergePR matching SHA: %v", err)
	}
	last := strings.Join(calls[len(calls)-1], " ")
	if !strings.Contains(last, "--match-head-commit abc1234") || !strings.Contains(last, "--delete-branch") {
		t.Fatalf("unexpected merge invocation: %s", last)
	}

	// CreatePR parses URL from gh stdout.
	created, err := gh.CreatePR(context.Background(), "/work/hive", CreateRequest{Title: "Test PR", Body: "desc", Draft: true})
	if err != nil || created.Number != 99 {
		t.Fatalf("CreatePR = (%+v, %v)", created, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubRESTFallback(t *testing.T) {
	ref, _ := prwatch.ParsePRURL("https://github.com/acme/hive/pull/7")
	gh := GitHub{
		APIBaseURL: "https://api.example.test",
		Token:      "tok-123",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer tok-123" || r.URL.Path != "/repos/acme/hive/pulls/7" {
					t.Errorf("unexpected REST request: %s %v", r.URL.String(), r.Header)
				}
				body := `{
					"html_url": "https://github.com/acme/hive/pull/7",
					"state": "closed",
					"merged": true,
					"title": "Merged PR",
					"draft": false,
					"mergeable": false,
					"mergeable_state": "dirty",
					"head": {"sha": "deadbeef", "ref": "feat"},
					"base": {"ref": "main"}
				}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		},
		Run: func(context.Context, string, string, ...string) ([]byte, error) {
			return nil, errors.New("gh not installed")
		},
	}
	snap, err := gh.FetchSnapshot(context.Background(), "", ref)
	if err != nil {
		t.Fatalf("REST fallback failed: %v", err)
	}
	if snap.State != prwatch.StateMerged || snap.HeadSHA != "deadbeef" || !snap.HasConflicts {
		t.Fatalf("unexpected REST snapshot: %+v", snap)
	}
}
