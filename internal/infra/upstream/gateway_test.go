package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

type sink struct{ strings.Builder }

func (*sink) Close() error { return nil }

func TestSnapshotIsolation(t *testing.T) {
	s := settings(t)
	ctx := t.Context()
	for name, spec := range map[string]mcpconfig.Server{
		"one":     {Command: "/usr/bin/env", Env: map[string]string{"BRIDGE": "${PRIVATE}", "LANG": "${LC}"}},
		"missing": {Command: "/bin/cat", Env: map[string]string{"KEY": "${NOT_FOUND}"}},
		"two":     {Command: "/bin/cat"},
		"http":    {URL: "https://example.invalid"},
	} {
		if err := s.Change(ctx, "", name, "add", spec); err != nil {
			t.Fatal(err)
		}
	}
	g := Gateway{Settings: s, Env: []string{"LC=C", "LANG=other", "PRIVATE=value", "HOME=/temp", "SECRET=hidden", "bad"}}
	dir := t.TempDir()
	before := g.Snapshot()
	a := before(dir, dir)
	if a.Identity == "" || !strings.Contains(a.Warning, "NOT_FOUND") || strings.Contains(a.Warning, "value") || a.Servers["missing"] != nil {
		t.Fatal(a.Identity, a.Warning)
	}
	var out sink
	if err := a.Servers["one"](ctx, io.NopCloser(strings.NewReader("")), &out); err != nil || out.String() != "BRIDGE=value\nHOME=/temp\nLANG=C\n" {
		t.Fatal(err, out.String())
	}
	if err := s.Change(ctx, dir, "one", "disable", mcpconfig.Server{}); err != nil {
		t.Fatal(err)
	}
	if before(dir, dir).Identity != a.Identity || g.Snapshot()(dir, dir).Identity == a.Identity || g.Snapshot()("/other", dir).Identity != a.Identity {
		t.Fatal("scope leaked")
	}
	g.Env[2] = "PRIVATE=new"
	if g.Snapshot()("/other", dir).Identity != a.Identity {
		t.Fatal("credentials hashed")
	}
	if err := os.WriteFile(filepath.Join(s.Home, settingsFile), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if failed := g.Snapshot()(dir, dir); failed.Warning == "" || len(failed.Servers) > 0 {
		t.Fatal(failed)
	}
}

func TestCommandFailureAndCancellation(t *testing.T) {
	for _, path := range []string{"/bin/false", "/not/here", "/bin/cat"} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		in, write := io.Pipe()
		defer write.Close()
		defer in.Close()
		f := command(t.TempDir(), mcpconfig.Resolved{Environment: map[string]string{}, Spec: mcpconfig.Server{Command: path}}, os.LookupEnv)
		var out sink
		want := errCommand
		if path == "/bin/cat" {
			want = context.DeadlineExceeded
		}
		if err := f(ctx, in, &out); !errors.Is(err, want) || out.Len() > 0 {
			t.Fatal(path, err, out.String())
		}
	}
}

type roundtrip func(*http.Request) (*http.Response, error)

func (f roundtrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
func TestBearerResolvedOnlyByOwner(t *testing.T) {
	s := settings(t)
	ctx := t.Context()
	v := mcpconfig.Server{URL: "https://example.invalid/mcp", BearerEnv: "EXTERNAL_BEARER"}
	if err := s.Change(ctx, "", "remote", "add", v); err != nil {
		t.Fatal(err)
	}
	unavailable := mcpconfig.Server{URL: v.URL, OAuth: &mcpconfig.OAuth{}}
	if err := s.Change(ctx, "", "other", "add", unavailable); err != nil {
		t.Fatal(err)
	}
	calls := 0
	g := Gateway{Settings: s, Env: []string{"EXTERNAL_BEARER=private-example"}, Transport: roundtrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Header.Get("Authorization") != "Bearer private-example" || req.URL.String() != v.URL || req.Method != "POST" {
			t.Error("credential misrouted")
		}
		body, _ := io.ReadAll(req.Body)
		if strings.Contains(string(body), "private-example") {
			t.Error("HTTP body contains a secret")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":"check","result":{}}`))}, nil
	})}
	a := g.Snapshot()("/project", "/project")
	if calls != 0 || len(a.Servers) != 1 || a.Servers["remote"] == nil || !strings.Contains(a.Warning, "other") {
		t.Fatal(a.Warning)
	}
	var out sink
	q := `{"jsonrpc":"2.0","id":"check","method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	if err := a.Servers["remote"](ctx, io.NopCloser(strings.NewReader(q)), &out); err != nil || calls != 1 || !strings.Contains(out.String(), `"result":{}`) || strings.Contains(out.String(), "private-example") {
		t.Fatal(err, calls, out.String())
	}
}

// stuck is an output whose reader stopped reading and that cannot be closed.
type stuck struct {
	once    *sync.Once
	entered chan struct{}
}

func (s stuck) Write([]byte) (int, error) {
	s.once.Do(func() { close(s.entered) })
	select {}
}
func (stuck) Close() error { return nil }

func TestCancelWithBlockedOutputLeavesNoProcess(t *testing.T) {
	for name, script := range map[string]string{
		"writing": `echo $$ > pids; sleep 60 & echo $! >> pids; exec yes`,
		"exited":  `sleep 60 & echo $! > pids; echo ready`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dir := t.TempDir()
			serve := command(dir, mcpconfig.Resolved{Environment: map[string]string{}, Spec: mcpconfig.Server{Command: "/bin/sh", Args: []string{"-c", script}}}, os.LookupEnv)
			in, write := io.Pipe()
			defer write.Close()
			out, done := stuck{new(sync.Once), make(chan struct{})}, make(chan error, 1)
			go func() { done <- serve(ctx, in, out) }()
			<-out.entered
			if name == "exited" {
				time.Sleep(200 * time.Millisecond) // let the shell go first
			}
			raw, err := os.ReadFile(filepath.Join(dir, "pids"))
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("still waits for the blocked write")
			}
			for field := range strings.FieldsSeq(string(raw)) {
				pid, err := strconv.Atoi(field)
				if err != nil {
					t.Fatal(err)
				}
				gone := false
				for range 100 {
					if gone = syscall.Kill(pid, 0) != nil; gone {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if !gone {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Errorf("process %d survived", pid)
				}
			}
		})
	}
}
