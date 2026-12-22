package mcpdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestRelayLimitsAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, r := binding(t)
	start := make(chan struct{}, maxRelayConcurrency)
	call := agent.Delegate(func(ctx context.Context, in agent.ToolInput) (agent.Child, error) {
		switch in.Task {
		case "block":
			start <- struct{}{}
			<-ctx.Done()
			return agent.Child{}, ctx.Err()
		case "reject":
			return agent.Child{}, errors.New("private error")
		}
		return agent.Child{Thread: "child", Status: "complete", Text: in.Task}, nil
	})
	r.Delegate = &call
	set, closeSession, err := b.Bind(ctx, r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession()
	dir := set.Servers["hive"].Args[3]
	fn := Relay(dir)
	if got, err := fn(ctx, agent.ToolInput{Task: "hi"}); err != nil || got.Text != "hi" {
		t.Fatal(got, err)
	}
	if _, err := fn(ctx, agent.ToolInput{Task: "reject"}); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range maxRelayConcurrency {
		wg.Go(func() {
			if _, err := fn(ctx, agent.ToolInput{Task: "block"}); err == nil {
				t.Error("not canceled")
			}
		})
	}
	for range maxRelayConcurrency {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-start:
		}
	}
	if _, err := fn(ctx, agent.ToolInput{Task: "overflow"}); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	closeSession()
	wg.Wait()
	if _, err := fn(ctx, agent.ToolInput{}); err == nil {
		t.Fatal("expired")
	}
	if _, err := startRelay(ctx, dir, call); err == nil {
		t.Fatal("expired")
	}
	cancel()
	if _, err := fn(ctx, agent.ToolInput{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRelayVisibilityAndBounds(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = publish(root, "msg", make(chan int)); err == nil {
		t.Fatal("invalid type")
	}
	if err = publish(root, "msg", answer{OK: true}); err != nil {
		t.Fatal(err)
	}
	var a answer
	if err = receive(root, "msg", maxReplyBytes, &a); err != nil || !a.OK {
		t.Fatal(err, a)
	}
	if err = publish(root, "missing/msg", a); err == nil {
		t.Fatal("wrote missing")
	}
	if err = root.Symlink("msg", "good-link"); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "good-link", maxReplyBytes, &a); err == nil {
		t.Fatal("followed link to private file")
	}
	if err = root.Chmod("msg", 0644); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "msg", maxReplyBytes, &a); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if err = root.Symlink("msg", "name"); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "name", maxReplyBytes, &a); err == nil {
		t.Fatal("followed symlink")
	}
	if err = root.WriteFile("large", make([]byte, maxRequestBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "large", maxRequestBytes, &a); !errors.Is(err, errUnavailable) {
		t.Fatal("oversize request:", err)
	}
	if err = root.WriteFile("large-reply", make([]byte, maxReplyBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "large-reply", maxReplyBytes, &a); !errors.Is(err, errUnavailable) {
		t.Fatal("oversize reply:", err)
	}
	if err = root.WriteFile("running-xyz", []byte("bad json"), 0600); err != nil {
		t.Fatal(err)
	}
	respond(t.Context(), root, "xyz", nil)
	if err = receive(root, "reply-xyz", maxReplyBytes, &a); err != nil || a.OK {
		t.Fatal(err, a)
	}
	if _, err = Relay(dir)(t.Context(), agent.ToolInput{}); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if err = root.WriteFile("grant.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	expired, stop := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer stop()
	if _, err = Relay(dir)(expired, agent.ToolInput{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "request-*"))
	if len(leftovers) != 0 || strings.Contains(a.Child.Text, "private") {
		t.Fatal(leftovers, a)
	}
}

func TestRelayWaitAgentsBatchAndBounds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	const childBodyBytes = 32 << 10
	wantChildren := make([]agent.Child, 8)
	threads := make([]string, 8)
	for i := range wantChildren {
		id := fmt.Sprintf("child-%032x", i+1)
		threads[i] = id
		prefix := fmt.Sprintf("<child-%d>", i)
		body := prefix + strings.Repeat("<", childBodyBytes-len(prefix))
		wantChildren[i] = agent.Child{
			Thread:    id,
			Status:    "completed",
			Text:      body,
			Truncated: true,
		}
	}
	wantBatch := agent.Child{Status: "completed", Children: wantChildren}
	encoded, err := json.Marshal(answer{Child: wantBatch, OK: true})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(encoded)) <= 6*maxRequestBytes || int64(len(encoded)) > maxReplyBytes {
		t.Fatalf("unexpected encoded batch size %d (request limit %d, reply limit %d)", len(encoded), maxRequestBytes, maxReplyBytes)
	}

	b, r := binding(t)
	var dispatched atomic.Int32
	call := agent.Delegate(func(_ context.Context, in agent.ToolInput) (agent.Child, error) {
		dispatched.Add(1)
		switch in.Op {
		case "wait_agents":
			return wantBatch, nil
		case "oversize_reply":
			return agent.Child{
				Thread: "child-oversize",
				Status: "completed",
				Text:   strings.Repeat("<", int(maxReplyBytes)/6+1),
			}, nil
		default:
			return agent.Child{Thread: "unexpected", Status: "completed"}, nil
		}
	})
	r.Delegate = &call
	set, closeSession, err := b.Bind(ctx, r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession()
	dir := set.Servers["hive"].Args[3]
	fn := Relay(dir)

	got, err := fn(ctx, agent.ToolInput{Op: "wait_agents", Threads: threads})
	if err != nil {
		t.Fatalf("wait_agents 8x32KiB batch failed: %v", err)
	}
	if got.Status != wantBatch.Status || len(got.Children) != len(wantChildren) {
		t.Fatalf("got status=%q len=%d, want status=%q len=%d", got.Status, len(got.Children), wantBatch.Status, len(wantChildren))
	}
	for i, want := range wantChildren {
		c := got.Children[i]
		if c.Thread != want.Thread || c.Status != want.Status || c.Truncated != want.Truncated || c.Text != want.Text {
			t.Fatalf("child[%d] mismatch: thread=%q status=%q truncated=%v textLen=%d", i, c.Thread, c.Status, c.Truncated, len(c.Text))
		}
	}

	if _, err := fn(ctx, agent.ToolInput{Op: "oversize_reply"}); !errors.Is(err, errUnavailable) {
		t.Fatalf("oversize reply: got %v, want %v", err, errUnavailable)
	}

	beforeOversizeReq := dispatched.Load()
	if _, err := fn(ctx, agent.ToolInput{Task: strings.Repeat("a", maxRequestBytes)}); !errors.Is(err, errUnavailable) {
		t.Fatalf("oversize request: got %v, want %v", err, errUnavailable)
	}
	if dispatched.Load() != beforeOversizeReq {
		t.Fatalf("oversize request was dispatched (%d -> %d)", beforeOversizeReq, dispatched.Load())
	}

	for _, pattern := range []string{"request-*", "reply-*"} {
		leftovers, _ := filepath.Glob(filepath.Join(dir, pattern))
		if len(leftovers) != 0 {
			t.Fatalf("leftover %s files: %v", pattern, leftovers)
		}
	}
}
