package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/ipc"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
)

// A real child using the test binary and a private, short socket pathname.
// Restricted builders can still test all command, gate and protocol paths
// independently through socketpair and injected launcher boundaries.
func TestLocalBackgroundSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hv-local-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "preflight"))
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Log("cannot bind Unix sockets, testing the real fallback:", err)
		verifySocketUnavailable(t, dir)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	w := setup(t)
	isolate(t, w)
	t.Setenv("HIVE_HOME", dir)
	t.Setenv("HIVE_NO_SERVER", "")
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var done <-chan error
	b := bootstrap{dir: dir, locks: db, connect: ipc.Connect, start: func(path string) (<-chan error, error) {
		done, err = background(path)
		return done, err
	}}
	defer func() {
		if done == nil {
			return
		}
		if r, err := ipc.Connect(dir); err == nil && r != nil {
			_, _ = serverCommand(ctx, r, host.Shutdown)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("child did not exit")
		}
	}()
	if _, err = b.open(ctx); err != nil {
		t.Fatal(err)
	}
	if s := invoke(t, 0, "serve", "status"); !strings.Contains(s, "30m") {
		t.Fatal(s)
	}
	invoke(t, 0, "thread", "start", "--detach", "--request-id", "first", w.dir, "hi")
	if s := invoke(t, 0, "thread", "follow", "first", "first"); !strings.Contains(s, "echo hi") {
		t.Fatal(s)
	}
	if s := invoke(t, 0, "thread", "list"); !strings.Contains(s, "first") {
		t.Fatal(s)
	}
	t.Setenv("CODEX_HOME", filepath.Join(dir, "other"))
	if s := invoke(t, 1, "thread", "list"); !strings.Contains(s, "configuration paths differ") {
		t.Fatal(s)
	}
}

func verifySocketUnavailable(t *testing.T, dir string) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	t.Setenv("HIVE_HOME", dir)
	t.Setenv("HIVE_NO_SERVER", "")
	out := invoke(t, 1, "thread", "start", "--detach", w.dir, "never delivered")
	if !strings.Contains(out, "Unix socket") || !strings.Contains(out, "requires") {
		t.Fatal(out)
	}
	if got := invoke(t, 0, "thread", "list", "--json"); got != "[]\n" {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "-p", "hi"); !strings.Contains(got, "echo hi") {
		t.Fatal(got)
	}
}

func TestServerLeasePrecedesRecoveryAndListeners(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	dir, err := home()
	if err != nil {
		t.Fatal(err)
	}
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lease, err := ipc.AcquireServer(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	e := endpoints{serve: func(context.Context, string, tx.Locker, host.Executor) error {
		t.Fatal("second server reached listener startup")
		return nil
	}}
	for _, args := range [][]string{{"serve"}, {"up", "--listen", "127.0.0.1:0"}} {
		var out bytes.Buffer
		if code := e.run(t.Context(), args, os.Stdin, &out, &out); code != 1 || !strings.Contains(out.String(), "already running") {
			t.Fatalf("duplicate %v returned %d %s", args, code, out.String())
		}
	}
	lease.Release()
	if err := lease.Serve(t.Context(), dir, ipc.Settings{}, nil); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatal(err)
	}
	next, err := ipc.AcquireServer(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	next.Release()
}

func TestUnsupportedUnixSocketClassification(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	denied := &net.OpError{Op: "listen", Net: "unix", Err: syscall.EPERM}
	var log bytes.Buffer
	e := endpoints{serve: func(context.Context, string, tx.Locker, host.Executor) error { return denied }}
	if n := e.run(t.Context(), []string{"serve"}, os.Stdin, &log, &log); n != noSocketExit {
		t.Fatal(n, log.String())
	}
	for _, err := range []error{syscall.EPERM, &net.OpError{Op: "dial", Net: "unix", Err: syscall.EPERM}, &net.OpError{Op: "listen", Net: "tcp", Err: syscall.EPERM}, &net.OpError{Op: "listen", Net: "unix", Err: syscall.EADDRINUSE}} {
		if bindUnavailable(err) {
			t.Fatalf("unsafe downgrade on %v", err)
		}
	}
	// A pathname longer than sockaddr_un permits cannot leave a server
	// running, including on builders allowed to bind a socket.
	verifySocketUnavailable(t, filepath.Join(w.dir, strings.Repeat("x", 128)))
}
