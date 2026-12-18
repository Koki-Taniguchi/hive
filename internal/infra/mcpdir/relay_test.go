package mcpdir

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestRelayLimitsAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, r := binding(t)
	start := make(chan struct{}, 4)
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
	for range 4 {
		wg.Go(func() {
			if _, err := fn(ctx, agent.ToolInput{Task: "block"}); err == nil {
				t.Error("not canceled")
			}
		})
	}
	for range 4 {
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
	if err = receive(root, "msg", &a); err != nil || !a.OK {
		t.Fatal(err, a)
	}
	if err = publish(root, "missing/msg", a); err == nil {
		t.Fatal("wrote missing")
	}
	if err = root.Symlink("msg", "good-link"); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "good-link", &a); err == nil {
		t.Fatal("followed link to private file")
	}
	if err = root.Chmod("msg", 0644); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "msg", &a); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if err = root.Symlink("msg", "name"); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "name", &a); err == nil {
		t.Fatal("followed symlink")
	}
	if err = root.WriteFile("large", make([]byte, 256<<10+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err = receive(root, "large", &a); err == nil {
		t.Fatal("oversize")
	}
	if err = root.WriteFile("running-xyz", []byte("bad json"), 0600); err != nil {
		t.Fatal(err)
	}
	respond(t.Context(), root, "xyz", nil)
	if err = receive(root, "reply-xyz", &a); err != nil || a.OK {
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
