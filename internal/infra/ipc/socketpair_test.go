package ipc

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

// Exercise the kernel's stream transport even where binding a path is
// prohibited. TestUnixLifecycle separately checks bind, discovery and cleanup.
type pairListener struct {
	next   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pairListener) Addr() net.Addr { return &net.UnixAddr{Net: "unix"} }
func (l *pairListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pairListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.next:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pairListener) dial(ctx context.Context) (net.Conn, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	a, b := os.NewFile(uintptr(fds[0]), "client"), os.NewFile(uintptr(fds[1]), "server")
	defer a.Close()
	defer b.Close()
	client, err := net.FileConn(a)
	if err != nil {
		return nil, err
	}
	server, err := net.FileConn(b)
	if err != nil {
		client.Close()
		return nil, err
	}
	select {
	case l.next <- server:
		return client, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.closed:
		err = net.ErrClosed
	}
	client.Close()
	server.Close()
	return nil, err
}

func TestUnixPairStopDuringApproval(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	api, _, _ := newHost(t, func(run context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		if h.Ask(q.Key, "action", "confirm") {
			t.Error("approved after stop")
		}
		return agent.Result{}, run.Err()
	})
	s := &Server{token: secret(), api: api}
	l := &pairListener{next: make(chan net.Conn), closed: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, l) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	r := Remote{token: s.token, dial: l.dial}
	c, err := l.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	if err := json.NewEncoder(c).Encode(command{Version: version, Token: s.token, Request: start("pending")}); err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(c)
	var a, b frame
	if err := d.Decode(&a); err != nil || a.Started == nil {
		t.Fatal("no acknowledgement", a, err)
	}
	if err := d.Decode(&b); err != nil || b.Ask == nil {
		t.Fatal("no approval", b, err)
	}
	call(t, ctx, r, host.Request{Op: host.Stop, Thread: "pending", Key: "pending"})
	for {
		v := call(t, ctx, r, host.Request{Op: host.Show, Thread: "pending"}).Timeline
		if v.Thread.Active == "" {
			if len(v.Turns) != 1 || v.Turns[0].Status != domain.Interrupted {
				t.Fatal(v)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestTokenAndEndpointSafety(t *testing.T) {
	api, db, dir := newHost(t, nil)
	tok := secret()
	if err := saveToken(dir, tok); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, tokenFile)
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal(info, err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != tok {
		t.Fatal(err)
	}
	for _, base := range []string{bindFile, socketFile} {
		name := filepath.Join(dir, base)
		if err := os.Symlink(file, name); err != nil {
			t.Fatal(err)
		}
		if r, err := Connect(dir); base == socketFile && (r != nil || err == nil) {
			t.Fatal("unsafe endpoint accepted")
		}
		if err := Serve(t.Context(), dir, db, api); err == nil || !strings.Contains(err.Error(), "refusing to replace "+name) {
			t.Fatal("should reject before bind", err)
		}
		if dest, err := os.Readlink(name); err != nil || dest != file {
			t.Fatal("existing file damaged", dest, err)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}
