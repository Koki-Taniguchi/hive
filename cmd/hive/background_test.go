package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
)

func bootstrapDB(t *testing.T) (*journal.DB, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, dir
}

func TestSharedBootstrapReconnectAndNoRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, dir := bootstrapDB(t)
	var starts, reads, sends atomic.Int32
	remote := adminHost(func(ctx context.Context, q host.Request) (host.Response, error) {
		switch q.Op {
		case host.ServerStatus:
			return host.Response{Server: &host.ServerInfo{PID: 123, Profile: serverProfile()}}, nil
		case host.List:
			reads.Add(1)
			return host.Response{}, nil
		case host.Send:
			sends.Add(1)
			return host.Response{}, io.ErrUnexpectedEOF
		}
		t.Error(q)
		return host.Response{}, errors.New("unexpected request")
	})
	release := make(chan func(), 2)
	var probes atomic.Int32
	b := bootstrap{dir: dir, locks: db, start: func(path string) (<-chan error, error) {
		starts.Add(1)
		if path != dir {
			t.Error("startup directory changed")
		}
		unlock, ok, err := db.TryThreadLock(ctx, "@server")
		if err != nil || !ok {
			return nil, errors.New("child did not acquire its lock")
		}
		release <- unlock
		return make(chan error), nil
	}, connect: func(path string) (host.Executor, error) {
		if path != dir {
			t.Error(path)
		}
		switch probes.Add(1) {
		case 1:
			return nil, os.ErrNotExist
		case 2:
			return nil, syscall.ECONNREFUSED
		case 3:
			return nil, nil
		}
		return remote, nil
	}}
	const clients = 16
	var wg sync.WaitGroup
	for range clients {
		wg.Go(func() {
			client, err := b.open(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err = client.Call(ctx, host.Request{Op: host.List}, host.Events{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if starts.Load() != 1 || reads.Load() != clients {
		t.Fatal(starts.Load(), reads.Load())
	}
	c, err := b.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	(<-release)()
	if _, err = c.Call(ctx, host.Request{Op: host.Send}, host.Events{}); !errors.Is(err, io.ErrUnexpectedEOF) || sends.Load() != 1 || starts.Load() != 2 {
		t.Fatal(err, sends.Load(), starts.Load())
	}
	(<-release)()
}

func TestBackgroundModelCheckOnlyUsesAnExistingMatchingProfile(t *testing.T) {
	ctx := t.Context()
	var peer host.Executor
	c := persistentClient{bootstrap{
		connect: func(string) (host.Executor, error) { return peer, nil },
		start: func(string) (<-chan error, error) {
			t.Fatal("a timer started a new server")
			return nil, nil
		},
	}}
	check := func() error {
		_, err := c.Call(ctx, host.Request{Op: host.CheckModels, Provider: "agy"}, host.Events{})
		return err
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	profile, checks := "another profile", 0
	peer = adminHost(func(_ context.Context, q host.Request) (host.Response, error) {
		switch q.Op {
		case host.ServerStatus:
			return host.Response{Server: &host.ServerInfo{PID: 1, Profile: profile}}, nil
		case host.CheckModels, host.Usage:
			checks++
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	if err := check(); err == nil || checks != 0 {
		t.Fatal(err, checks)
	}
	profile = serverProfile()
	if err := check(); err != nil || checks != 1 {
		t.Fatal(err, checks)
	}
	q := host.Request{Op: host.Usage, Provider: "agy", Refresh: true, Background: true}
	if _, err := c.Call(ctx, q, host.Events{}); err != nil || checks != 2 {
		t.Fatal(err, checks)
	}
	peer = nil
	if _, err := c.Call(ctx, q, host.Events{}); err != nil || checks != 2 {
		t.Fatal(err, checks)
	}
}

type startupFault struct{ tx.Locker }

func (f startupFault) TryThreadLock(ctx context.Context, key string) (func(), bool, error) {
	if key == "@server" {
		return nil, false, os.ErrClosed
	}
	return f.Locker.TryThreadLock(ctx, key)
}

func TestStartupFailureNeverFallsBack(t *testing.T) {
	ctx := t.Context()
	db, dir := bootstrapDB(t)
	b := bootstrap{dir: dir, locks: db, connect: func(string) (host.Executor, error) { return nil, nil }, start: func(string) (<-chan error, error) { return nil, os.ErrPermission }}
	if _, err := b.open(ctx); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	b.locks = startupFault{db}
	if _, err := (persistentClient{b}).Call(ctx, host.Request{Op: host.List}, host.Events{}); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	b.locks = db
	unlock, ok, err := db.TryThreadLock(ctx, "@launch")
	if err != nil || !ok {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
	defer cancel()
	if _, err := b.ready(limited); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	unlock()
	if _, err := b.ready(limited); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	b.connect = func(string) (host.Executor, error) { return nil, nil }
	b.start = func(string) (<-chan error, error) {
		done := make(chan error, 1)
		done <- os.ErrNotExist
		return done, nil
	}
	if _, err := b.ready(ctx); err == nil || !strings.Contains(err.Error(), "HIVE_NO_SERVER=1") {
		t.Fatal(err)
	}
	unlock, ok, err = db.TryThreadLock(ctx, "@server")
	if err != nil || !ok {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := b.acquire(limited); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	wait, abort := context.WithCancel(ctx)
	b.connect = func(string) (host.Executor, error) { abort(); return nil, nil }
	if _, err := b.ready(wait); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	b.connect = func(string) (host.Executor, error) { return nil, os.ErrPermission }
	if _, err := b.ready(ctx); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	b.connect = func(string) (host.Executor, error) {
		return adminHost(func(context.Context, host.Request) (host.Response, error) {
			return host.Response{Server: &host.ServerInfo{PID: 1, Profile: "other"}}, nil
		}), nil
	}
	if _, err := b.ready(ctx); err == nil || !strings.Contains(err.Error(), "configuration paths differ") {
		t.Fatal(err)
	}
}

func TestBootstrapRecyclesIdleStaleBuildAndKeepsBusyDaemon(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, dir := bootstrapDB(t)

	// Simulate an existing idle daemon with an outdated build hash holding @server.
	oldUnlock, ok, err := db.TryThreadLock(ctx, "@server")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	var stopped, started atomic.Int32
	currentBuild := "new-build-hash"
	var newUnlock func()
	oldPeer := adminHost(func(_ context.Context, q host.Request) (host.Response, error) {
		switch q.Op {
		case host.ServerStatus:
			return host.Response{Server: &host.ServerInfo{PID: 10, Profile: serverProfile(), Build: "old-build-hash"}}, nil
		case host.Shutdown:
			stopped.Add(1)
			go func() {
				time.Sleep(10 * time.Millisecond)
				oldUnlock()
			}()
			return host.Response{Server: &host.ServerInfo{PID: 10}}, nil
		}
		return host.Response{}, errors.New("unexpected")
	})
	newPeer := adminHost(func(_ context.Context, q host.Request) (host.Response, error) {
		if q.Op == host.ServerStatus {
			return host.Response{Server: &host.ServerInfo{PID: 20, Profile: serverProfile(), Build: currentBuild}}, nil
		}
		return host.Response{}, nil
	})
	b := bootstrap{
		dir:   dir,
		locks: db,
		build: currentBuild,
		connect: func(string) (host.Executor, error) {
			if started.Load() > 0 {
				return newPeer, nil
			}
			return oldPeer, nil
		},
		start: func(string) (<-chan error, error) {
			started.Add(1)
			u, ok, err := db.TryThreadLock(ctx, "@server")
			if err != nil || !ok {
				return nil, errors.New("could not acquire @server")
			}
			newUnlock = u
			return make(chan error), nil
		},
	}
	peer, err := b.ready(ctx)
	if err != nil || stopped.Load() != 1 || started.Load() != 1 {
		t.Fatalf("recycle failed: err=%v stopped=%d started=%d", err, stopped.Load(), started.Load())
	}
	if newUnlock != nil {
		newUnlock()
	}
	if info, err := serverCommand(ctx, peer, host.ServerStatus); err != nil || info.PID != 20 {
		t.Fatalf("expected new daemon PID 20, got (%+v, %v)", info, err)
	}

	// If the stale daemon is busy (Shutdown rejected), reuse it safely without killing active work.
	busyUnlock, ok, err := db.TryThreadLock(ctx, "@server")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer busyUnlock()
	busyStarts := 0
	busyPeer := adminHost(func(_ context.Context, q host.Request) (host.Response, error) {
		switch q.Op {
		case host.ServerStatus:
			return host.Response{Server: &host.ServerInfo{PID: 30, Profile: serverProfile(), Build: "old-build-hash", Running: 1}}, nil
		case host.Shutdown:
			return host.Response{}, errors.New("busy")
		}
		return host.Response{}, nil
	})
	bBusy := bootstrap{
		dir:     dir,
		locks:   db,
		build:   currentBuild,
		connect: func(string) (host.Executor, error) { return busyPeer, nil },
		start:   func(string) (<-chan error, error) { busyStarts++; return make(chan error), nil },
	}
	if peer, err := bBusy.ready(ctx); err != nil || busyStarts != 0 || peer == nil {
		t.Fatalf("busy stale daemon should be reused safely: err=%v starts=%d", err, busyStarts)
	}

	// Opening a session reports the stale server once, later calls stay silent.
	var stale []int
	bBusy.stale = func(v host.ServerInfo) { stale = append(stale, v.PID) }
	peer, err = bBusy.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Call(ctx, host.Request{Op: host.List}, host.Events{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stale, []int{30}) {
		t.Fatalf("stale server reports: %v", stale)
	}
}

func TestInvalidEndpointNeverStartsDetachedChild(t *testing.T) {
	db, dir := bootstrapDB(t)
	calls := 0
	b := bootstrap{dir: dir, locks: db,
		connect: func(string) (host.Executor, error) { return nil, os.ErrPermission },
		start:   func(string) (<-chan error, error) { calls++; return make(chan error), nil },
	}
	if _, err := b.open(t.Context()); !errors.Is(err, os.ErrPermission) || calls != 0 {
		t.Fatalf("started %d children, err=%v", calls, err)
	}
	release, free, err := db.TryThreadLock(t.Context(), "@server")
	if err != nil || !free {
		t.Fatal(free, err)
	}
	release()
}

func TestDetachedChildAndDirectOptOut(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	if _, err := launchServer(filepath.Join(w.dir, "missing"), w.dir); err == nil {
		t.Fatal("spawn missing executable")
	}
	// An invalid endpoint makes the real child exit before net.Listen.
	dir := filepath.Join(w.dir, "store")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hive.sock"), []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	exited, err := background(dir)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err == nil {
			t.Fatal("replaced ordinary file")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("server did not exit")
	}
	t.Setenv("HIVE_NO_SERVER", "")
	if got := invoke(t, 1, "thread", "start", "--detach", "hello"); !strings.Contains(got, "unsafe") {
		t.Fatal(got)
	}
	t.Setenv("HIVE_NO_SERVER", "1")
	if got := invoke(t, 0, "thread", "list", "--json"); got != "[]\n" {
		t.Fatal(got)
	}
	if got := invoke(t, 1, "thread", "start", "--detach", "hello"); !strings.Contains(got, "requires") {
		t.Fatal(got)
	}
}

func TestLaunchServerResolvesRelativeManagedPolicy(t *testing.T) {
	clientDir := t.TempDir()
	serverDir := t.TempDir()
	t.Chdir(clientDir)

	relPath := filepath.Join("configs", "managed-policy.json")
	wantAbs, err := filepath.Abs(relPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(managedinfra.EnvPolicyPath, " "+relPath+" ")

	// Verify launchServer passes the resolved absolute path even though cmd.Dir is serverDir.
	outFile := filepath.Join(serverDir, "child-policy.txt")
	script := filepath.Join(t.TempDir(), "fake-hive.sh")
	body := "#!/bin/sh\nprintf '%s' \"$" + managedinfra.EnvPolicyPath + "\" > child-policy.txt\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	exited, err := launchServer(script, serverDir)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("fake server failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fake server timed out")
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != wantAbs {
		t.Fatalf("child received %s=%q, want %q", managedinfra.EnvPolicyPath, string(raw), wantAbs)
	}
}
