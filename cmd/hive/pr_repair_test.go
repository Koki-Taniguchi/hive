package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type repairClient struct{ fakeSCMClient }

func (c *repairClient) CheckoutHead(context.Context, string) (string, string, error) {
	return "topic", "a", nil
}

func TestPRRepairCommands(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	ref, _ := prwatch.ParsePRURL("https://github.com/acme/hive/pull/42")
	client := &repairClient{}
	client.current = "me"
	client.snap = prwatch.Snapshot{Ref: ref, State: prwatch.StateOpen, HeadBranch: "topic", HeadSHA: "a", Checks: []prwatch.Check{{Name: "ci", State: prwatch.CheckFailure, Required: true}}}
	var sent []usecase.Submit
	server := adminHost(func(_ context.Context, q host.Request) (host.Response, error) {
		switch q.Op {
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: q.Thread, Project: project}}}, nil
		case host.Follow:
			return host.Response{}, domain.ErrStale
		case host.Enqueue:
			if err := domain.Submission(q.Submit).Validate(); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, q.Submit)
			return host.Response{Enqueued: &usecase.EnqueueResult{Thread: q.Submit.Thread, Key: q.Submit.Key}}, nil
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	call := func(wantErr bool, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		err := managePRs(t.Context(), home, args, server, client, &out)
		if (err != nil) != wantErr {
			t.Fatalf("%v error=%v output=%q", args, err, out.String())
		}
		return out.String()
	}
	call(true, "watch", ref.URL, "--thread", "parent", "--owner", "worker")
	call(true, "watch", ref.URL, "--thread", "parent", "--fix", "--max-attempts", "0")
	call(true, "watch", ref.URL, "--thread", "parent", "--fix", "--max-attempts", "11")
	client.snap.HeadSHA = "changed"
	call(true, "watch", ref.URL, "--thread", "parent", "--fix")
	client.snap.HeadSHA = "a"
	out := call(false, "watch", "--thread", "parent", "--fix", "--owner", "worker", "--max-attempts", "2")
	if !strings.Contains(out, "owner=worker branch=topic attempts=0/2") {
		t.Fatal(out)
	}
	store := automation.NewPRWatchStore(home)
	watches, err := store.ListWatches(true)
	if err != nil || len(watches) != 1 {
		t.Fatal(watches, err)
	}
	id := watches[0].ID
	out = call(false, "check", id)
	if !strings.Contains(out, "events=1") || len(sent) != 1 || sent[0].Thread != "worker" || !strings.Contains(sent[0].Text, "PR repair attempt 1 of 2") {
		t.Fatal(out, sent)
	}
	call(false, "watch", ref.URL, "--thread", "parent", "--fix", "--owner", "worker", "--max-attempts", "2")
	call(false, "check", id)
	if out = call(false, "status", id); !strings.Contains(out, "attempts=1/2") || len(sent) != 1 {
		t.Fatal(out, sent)
	}
	client.snap.Checks[0].State = prwatch.CheckSuccess
	if out = call(false, "check", id); !strings.Contains(out, "Checks passed at a") || len(sent) != 2 || sent[1].Thread != "parent" {
		t.Fatal(out, sent)
	}
	call(false, "unwatch", id)
	out = call(false, "watch", ref.URL, "--thread", "parent", "--fix")
	if !strings.Contains(out, "owner=parent branch=topic attempts=0/3") {
		t.Fatal(out)
	}
}
