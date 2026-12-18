package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

// The substitute models only the endpoint's file type and bind/dial.
// Permissions, token file, locking, peers and dispatch are real.
type socketInfo struct{ os.FileInfo }

func (s socketInfo) Mode() os.FileMode { return os.ModeSocket | s.FileInfo.Mode().Perm() }
func endpointInfo(p string) (os.FileInfo, error) {
	v, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	return socketInfo{v}, nil
}

type readyListener struct {
	*pairListener
	ready     chan struct{}
	readyOnce sync.Once
}

func (l *readyListener) Accept() (net.Conn, error) {
	l.readyOnce.Do(func() { close(l.ready) })
	return l.pairListener.Accept()
}
func listener() *readyListener {
	return &readyListener{pairListener: &pairListener{next: make(chan net.Conn), closed: make(chan struct{})}, ready: make(chan struct{})}
}
func TestEndpointLifecycle(t *testing.T) {
	api, db, dir := newHost(t, nil)
	path := filepath.Join(dir, socketFile)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l := listener()
	u := sockets{
		stat: endpointInfo,
		listen: func(network, p string) (net.Listener, error) {
			if network != "unix" || p != path {
				return nil, errors.New("bad bind address")
			}
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				return nil, errors.New("stale endpoint was not removed")
			}
			return l, os.WriteFile(p, nil, 0600)
		},
		dial: func(ctx context.Context, network, p string) (net.Conn, error) {
			if network != "unix" || p != path {
				return nil, errors.New("bad dial address")
			}
			return l.dial(ctx)
		},
	}
	done := make(chan error, 1)
	go func() { done <- u.serve(ctx, dir, db, api) }()
	select {
	case <-l.ready:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if _, err := os.Lstat(filepath.Join(dir, tokenFile)); !os.IsNotExist(err) {
			t.Error("token leaked")
		}
	}()
	if err := u.serve(ctx, dir, db, api); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatal(err)
	}
	c, err := u.connect(dir)
	if err != nil || c == nil {
		t.Fatal(err)
	}
	if v := call(t, ctx, *c, host.Request{Op: host.List}); len(v.Threads) != 0 {
		t.Fatal(v)
	}
	u.dial = func(context.Context, string, string) (net.Conn, error) { return nil, io.ErrClosedPipe }
	c, err = u.connect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(ctx, start("no-retry"), host.Events{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
func TestEndpointDiscoveryErrors(t *testing.T) {
	api, db, dir := newHost(t, nil)
	path := filepath.Join(dir, socketFile)
	u := unix()
	u.stat = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
	if _, err := u.connect(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if err := u.serve(t.Context(), dir, db, api); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := u.serve(ctx, dir, db, api); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	u.stat = endpointInfo
	l := listener()
	u.listen = func(string, string) (net.Listener, error) { return l, nil }
	if err := u.serve(t.Context(), dir, db, api); !os.IsNotExist(err) {
		t.Fatal("chmod of missing path", err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := u.connect(dir); !os.IsNotExist(err) {
		t.Fatal("token absent", err)
	}
	if err := saveToken(path, "token"); err == nil {
		t.Fatal("temporary file in non-directory")
	}
	if err := saveToken(dir, "short"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.connect(dir); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatal("short token", err)
	}
	token := filepath.Join(dir, tokenFile)
	if err := os.Chmod(token, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := u.connect(dir); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatal("unsafe token accepted", err)
	}
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(token, 0700); err != nil {
		t.Fatal(err)
	}
	u.listen = func(network, path string) (net.Listener, error) { return listener(), os.WriteFile(path, nil, 0600) }
	if err := u.serve(t.Context(), dir, db, api); err == nil {
		t.Fatal("token rename should fail")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("listener bound before token publication", err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "keep"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := u.serve(t.Context(), dir, db, api); err == nil {
		t.Fatal("nonempty directory removed")
	}
	if err := (&Server{}).serve(t.Context(), l); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}

func TestRemoteDisconnectCases(t *testing.T) {
	for _, mode := range []string{"write", "eof", "cancel", "invalid", "answer"} {
		t.Run(mode, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var wg sync.WaitGroup
			defer wg.Wait()
			if mode == "write" {
				b.Close()
			} else {
				wg.Go(func() {
					defer b.Close()
					if !bufio.NewScanner(b).Scan() {
						return
					}
					switch mode {
					case "cancel":
						cancel()
						_, _ = io.Copy(io.Discard, b)
					case "invalid":
						_, _ = io.WriteString(b, "{}\n")
					case "answer":
						_ = json.NewEncoder(b).Encode(frame{Ask: &agent.Approval{Run: "stale"}, Nonce: "n"})
					}
				})
			}
			r := Remote{dial: func(context.Context) (net.Conn, error) { return a, nil }}
			_, err := r.Call(ctx, start("x"), host.Events{Confirm: func(context.Context, agent.Approval) agent.Decision {
				t.Fatal("unexpected approval")
				return agent.Decision{Allow: true}
			}})
			if err == nil {
				t.Fatal("no error after disconnect")
			}
			if mode == "eof" && !errors.Is(err, io.ErrUnexpectedEOF) || mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestApprovalAfterClientClosed(t *testing.T) {
	closed := make(chan struct{})
	asked := make(chan bool, 1)
	ctx, r := setup(t, func(c context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		select {
		case <-closed:
		case <-c.Done():
			return agent.Result{}, c.Err()
		}
		asked <- h.Ask(q.Key, "write", "text")
		return agent.Result{Text: "ok"}, nil
	})
	c, err := r.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(c).Encode(command{Version: version, Token: r.token, Request: start("x")}); err != nil {
		t.Fatal(err)
	}
	if !bufio.NewScanner(c).Scan() {
		t.Fatal("not admitted")
	}
	c.Close()
	close(closed)
	select {
	case ok := <-asked:
		if ok {
			t.Fatal("granted after disconnect")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
