package mcpdir

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

func echoStream(_ context.Context, in io.ReadCloser, out io.WriteCloser) error {
	_, err := io.Copy(out, in)
	return err
}

func allowServer(context.Context, string) error { return nil }

func own(tools agent.Upstream, authorize func(context.Context, string) error) func(agent.Grant, *agent.Delegate) Owner {
	return func(agent.Grant, *agent.Delegate) Owner { return Owner{tools, authorize} }
}

func settle(t *testing.T, before int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); runtime.NumGoroutine() > before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			stacks := make([]byte, 64<<10)
			t.Fatalf("goroutines left behind\n%s", stacks[:runtime.Stack(stacks, true)])
		}
	}
}

func TestOwnerAuthorizesEveryConnection(t *testing.T) {
	before := runtime.NumGoroutine()
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	b, r := binding(t)
	delegate := agent.Delegate(func(context.Context, agent.ToolInput) (agent.Child, error) { return agent.Child{}, nil })
	r.Delegate = &delegate
	r.Upstreams = &agent.Upstreams{Servers: map[string]agent.Upstream{"echo": echoStream}}
	var expired atomic.Bool
	authorize := func(_ context.Context, server string) error {
		if server != ownServer && server != "echo" {
			t.Error("server", server)
		}
		if expired.Load() {
			return errors.New("expired")
		}
		return nil
	}
	b.Own = func(g agent.Grant, d *agent.Delegate) Owner {
		if g != r.Grant || d != r.Delegate {
			t.Error("foreign turn")
		}
		return Owner{echoStream, authorize}
	}
	set, release, err := b.Bind(ctx, r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	dir := set.Servers["hive"].Args[3]
	if len(set.Servers) != 2 || !Owned(dir) {
		t.Fatal(set)
	}
	connections := map[string]func(io.Writer) error{
		"hive": func(w io.Writer) error { return ProxyTools(ctx, dir, strings.NewReader("ping"), w) },
		"echo": func(w io.Writer) error { return Proxy(ctx, dir, "echo", strings.NewReader("ping"), w) },
	}
	for name, open := range connections {
		var out strings.Builder
		if err := open(&out); err != nil || out.String() != "ping" {
			t.Fatal(name, err, out.String())
		}
	}
	if err := Proxy(ctx, dir, ownServer, nil, nil); err == nil {
		t.Fatal("reserved name used as an upstream")
	}
	expired.Store(true)
	for name, open := range connections {
		start := time.Now()
		var out strings.Builder
		if err := open(&out); !errors.Is(err, errUnavailable) || out.Len() > 0 || time.Since(start) > 2*time.Second {
			t.Fatal(name, err, out.String(), time.Since(start))
		}
	}
	release()
	if _, err := os.Stat(dir); !os.IsNotExist(err) || Owned(dir) {
		t.Fatal(err)
	}
	stop()
	settle(t, before)
}

func TestOwnerNameAndFailedBindings(t *testing.T) {
	if mcpconfig.ValidName(ownServer) {
		t.Fatal("a configured server could take the owner's stream")
	}
	before := runtime.NumGoroutine()
	b, r := binding(t)
	set, release, err := b.Bind(t.Context(), r, "codex", nil)
	if err != nil || Owned(set.Servers["hive"].Args[3]) {
		t.Fatal("stream without an owner", err)
	}
	release()
	b.Own = own(echoStream, nil)
	if _, _, err := b.Bind(t.Context(), r, "codex", nil); err == nil {
		t.Fatal("owner without authorization")
	}
	b.Own = own(echoStream, allowServer)
	r.Upstreams = &agent.Upstreams{Servers: map[string]agent.Upstream{ownServer: echoStream}}
	if _, _, err := b.Bind(t.Context(), r, "codex", nil); err == nil {
		t.Fatal("reserved upstream name")
	}
	r.Upstreams = nil
	// The Pi profile is rejected after the stream has started.
	if _, _, err := b.Bind(t.Context(), r, "pi", nil); err == nil {
		t.Fatal("relative Pi profile")
	}
	if files, err := os.ReadDir(b.Home); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	set, release, err = b.Bind(t.Context(), r, "pi", []string{"HOME=" + b.Home})
	if err != nil || len(set.Servers) != 1 {
		t.Fatal(set, err)
	}
	config, err := os.ReadFile(filepath.Join(set.PiDir, "mcp.json"))
	if err != nil || strings.Contains(string(config), r.Grant.Secret) {
		t.Fatal(err)
	}
	release()
	settle(t, before)
}

func TestLostReaderCancelsRunningCall(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	b, r := binding(t)
	started, ended := make(chan struct{}, 1), make(chan error, 1)
	b.Own = own(func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
		started <- struct{}{}
		<-ctx.Done()
		ended <- ctx.Err()
		return nil
	}, allowServer)
	set, release, err := b.Bind(ctx, r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	client, leave := context.WithCancel(ctx)
	defer leave()
	go func() { _ = ProxyTools(client, set.Servers["hive"].Args[3], strings.NewReader("x"), io.Discard) }()
	<-started
	// The request side is already closed. That alone must not cancel a call.
	select {
	case <-ended:
		t.Fatal("canceled a waiting client")
	case <-time.After(2*probeInterval + probeInterval/2):
	}
	leave()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("call outlived its client")
	}
}

func TestStalledReplyEndsWithItsReader(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	b, r := binding(t)
	ended := make(chan error, 1)
	b.Own = own(func(_ context.Context, _ io.ReadCloser, out io.WriteCloser) error {
		_, err := out.Write(make([]byte, 4<<20))
		ended <- err
		return err
	}, allowServer)
	set, release, err := b.Bind(ctx, r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	blocked, writer := io.Pipe()
	client, leave := context.WithCancel(ctx)
	defer leave()
	defer blocked.Close()
	left := make(chan struct{})
	go func() {
		defer close(left)
		_ = ProxyTools(client, set.Servers["hive"].Args[3], strings.NewReader(""), writer)
	}()
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-ended:
		t.Fatal("reply was not held back", err)
	default:
	}
	leave()
	select {
	case <-left:
	case <-ctx.Done():
		t.Fatal("canceled client waits for its reader")
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("lost reply reported as sent")
		}
	case <-ctx.Done():
		t.Fatal("writer still blocked")
	}
}
