package mcpdir

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func allowAll(context.Context) error { return nil }

func TestExternalStreams(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	b, r := binding(t)
	echo := func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
		_, err := io.Copy(out, in)
		return err
	}
	r.Upstreams = &agent.Upstreams{Servers: map[string]agent.Upstream{"echo": echo, "unused": echo}}
	set, release, err := b.Bind(ctx, r, "codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cmd := set.Servers["echo"]
	if cmd.Command != b.Executable || len(cmd.Args) != 6 || cmd.Args[5] != "echo" || cmd.Args[1] != "proxy" {
		t.Fatal(cmd)
	}
	dir := cmd.Args[3]
	text := strings.Repeat("line\n", 120000)
	var out strings.Builder
	if err := Proxy(ctx, dir, "echo", strings.NewReader(text), &out); err != nil || out.String() != text {
		t.Fatal(err, out.Len(), len(text))
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			msg := strings.Repeat(string(rune('a'+i)), 4000+i)
			var got strings.Builder
			if err := Proxy(ctx, dir, "echo", strings.NewReader(msg), &got); err != nil || got.String() != msg {
				t.Error("crossed streams", i, err, got.Len())
			}
		})
	}
	wg.Wait()
	release()
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestFIFOBoundary(t *testing.T) {
	b, r := binding(t)
	ctx := t.Context()
	r.Upstreams = &agent.Upstreams{Servers: map[string]agent.Upstream{"bad.name": nil}}
	if _, _, err := b.Bind(ctx, r, "codex", nil); err == nil {
		t.Fatal("bad name")
	}
	if _, err := startStreams(ctx, filepath.Join(b.Home, "absent"), map[string]agent.Upstream{"hi": func(context.Context, io.ReadCloser, io.WriteCloser) error { return nil }}, nil); err == nil {
		t.Fatal("no directory")
	}
	if err := Proxy(ctx, b.Home, "../x", nil, nil); err == nil {
		t.Fatal("bad path")
	}
	if err := Proxy(ctx, b.Home, "absent", nil, nil); err == nil {
		t.Fatal("missing pipe")
	}
	p := filepath.Join(b.Home, "regular")
	if err := os.WriteFile(p, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openPipe(p, os.O_RDONLY); err == nil {
		t.Fatal("regular file")
	}
	q := controlPath(b.Home, "partial")
	if err := syscall.Mkfifo(q, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Proxy(ctx, b.Home, "partial", nil, nil); err == nil {
		t.Fatal("missing request direction")
	}
	if err := syscall.Mkfifo(q+"-bad", 0600); err != nil {
		t.Fatal(err)
	}
	bad, err := preparePipe(q + "-bad")
	if err != nil {
		t.Fatal(err)
	}
	defer bad.reader.Close()
	if _, err = bad.guard.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(bad.accept(ctx), errUnavailable) {
		t.Fatal("invalid hello")
	}
}

func TestStreamingCancellation(t *testing.T) {
	for _, owner := range []bool{true, false} {
		ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
		client, cancel := context.WithCancel(ctx)
		dir := t.TempDir()
		linked := make(chan struct{})
		closeAll, err := startStreams(ctx, dir, map[string]agent.Upstream{"test": func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
			if _, e := out.Write([]byte("ok")); e != nil {
				return e
			}
			close(linked)
			<-ctx.Done()
			return ctx.Err()
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		in, src := io.Pipe()
		results := make(chan error, 1)
		go func() { results <- Proxy(client, dir, "test", in, io.Discard) }()
		select {
		case <-linked:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		time.Sleep(20 * time.Millisecond)
		if owner {
			closeAll()
		} else {
			cancel()
		}
		select {
		case err := <-results:
			if !owner && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		src.Close()
		in.Close()
		closeAll()
		cancel()
		stop()
	}
}

func TestPeerLostDuringHandshake(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	handler := func(context.Context, io.ReadCloser, io.WriteCloser) error { t.Error("unexpected"); return nil }
	id := ticket{1}
	acceptStream(ctx, dir, id, allowAll, handler)
	req, _ := id.paths(dir)
	if err := syscall.Mkfifo(req, 0600); err != nil {
		t.Fatal(err)
	}
	acceptStream(ctx, dir, id, allowAll, handler)
	f, err := openPipe(req, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err = f.Write([]byte{1}); err == nil {
		t.Fatal("closed pipe")
	}
	in := controlPath(dir, "silent")
	if err = syscall.Mkfifo(in, 0600); err != nil {
		t.Fatal(err)
	}
	sink, err := openPipe(in, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	timed, cancelWait := context.WithTimeout(ctx, 45*time.Millisecond)
	defer cancelWait()
	if err = Proxy(timed, dir, "silent", strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("no handshake")
	}
}
func TestAbandonedConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	dir := t.TempDir()
	ticketID := ticket{42}
	req, ans := ticketID.paths(dir)
	path := controlPath(dir, "drop")
	for _, p := range []string{req, ans, path} {
		if err := syscall.Mkfifo(p, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := openPipe(ans, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	timed, stop := context.WithCancel(ctx)
	stop()
	acceptStream(timed, dir, ticketID, allowAll, func(context.Context, io.ReadCloser, io.WriteCloser) error { t.Fatal("canceled"); return nil })
	ctl, err := preparePipe(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.reader.Close()
	defer ctl.guard.Close()
	if os.Geteuid() != 0 {
		if err = os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		if err = Proxy(ctx, dir, "drop", nil, nil); err == nil {
			t.Fatal("read-only directory")
		}
		if err = os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- Proxy(ctx, dir, "drop", nil, nil) }()
	var id ticket
	if _, err = io.ReadFull(ctl.reader, id[:]); err != nil {
		t.Fatal(err)
	}
	_, output := id.paths(dir)
	f, err := openPipe(output, os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err == nil || ctx.Err() != nil {
		t.Fatal(err)
	}
}

func TestFullGatewayCancelsPendingHandshake(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	stop, err := startStreams(ctx, dir, map[string]agent.Upstream{"slow": func(context.Context, io.ReadCloser, io.WriteCloser) error { t.Error("no ack"); return nil }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	w, err := openPipe(controlPath(dir, "slow"), os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for i := range 9 {
		id := ticket{byte(i)}
		in, out := id.paths(dir)
		for _, p := range []string{in, out} {
			if err := syscall.Mkfifo(p, 0600); err != nil {
				t.Fatal(err)
			}
		}
		p, err := preparePipe(out)
		if err != nil {
			t.Fatal(err)
		}
		defer p.guard.Close()
		defer p.reader.Close()
		if _, err = w.Write(id[:]); err != nil {
			t.Fatal(err)
		}
		if i < 8 && p.accept(ctx) != nil {
			t.Fatal("missing ack")
		}
	}
	time.Sleep(40 * time.Millisecond)
	stop()
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
}
