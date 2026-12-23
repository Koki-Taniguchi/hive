package ipc

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestLifecycleReservationsAndExpiry(t *testing.T) {
	now := time.Now()
	l := newLifecycle(Settings{Idle: time.Minute}, nil, func() { t.Error("canceled") })
	l.last = now
	if !l.enter(host.Send) || l.remaining(now.Add(time.Minute)) != time.Minute {
		t.Fatal("premature timeout")
	}
	if v, err := l.inspect(true); err == nil || v.Calls != 1 {
		t.Fatal(v, err)
	}
	l.leave()
	l.activity = func() (int, int) { return 1, 0 }
	if v, err := l.inspect(true); err == nil || v.Running != 1 {
		t.Fatal(v, err)
	}
	l.activity = func() (int, int) { return 0, 1 }
	if v, err := l.inspect(true); err == nil || v.Workers != 1 {
		t.Fatal(v, err)
	}
	if l.remaining(now.Add(time.Hour)) != time.Minute {
		t.Fatal("stopped while waking a queue")
	}
	l.activity = nil
	if l.remaining(now.Add(time.Hour+time.Second)) != 59*time.Second || l.remaining(now.Add(time.Hour+time.Minute)) != 0 || l.enter(host.Send) || l.enter(host.CheckModels) {
		t.Fatal("idle shutdown lost")
	}
	if _, err := l.inspect(false); err == nil || l.remaining(now) == 0 {
		t.Fatal("closing server reported ready")
	}
}

func TestAuthenticatedStatusAndStop(t *testing.T) {
	startNotify, release := make(chan struct{}), make(chan struct{})
	api, _, _ := newHost(t, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		close(startNotify)
		select {
		case <-release:
			return agent.Result{}, nil
		case <-ctx.Done():
			return agent.Result{}, ctx.Err()
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	l := listener()
	s := &Server{token: secret(), api: api, settings: Settings{Idle: time.Minute, Profile: "settings", Version: "1.2.3"}}
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, l) }()
	r := Remote{dial: l.dial, token: s.token}
	bad := Remote{dial: l.dial, token: secret()}
	stop := host.Request{Op: host.Shutdown}
	status := host.Request{Op: host.ServerStatus}
	if _, err := bad.Call(ctx, stop, host.Events{}); err == nil {
		t.Fatal("wrong token shut down server")
	}
	c, err := l.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = json.NewEncoder(c).Encode(command{Version: 1, Token: s.token, Request: stop}); err != nil {
		t.Fatal(err)
	}
	var f frame
	if json.NewDecoder(c).Decode(&f) != nil || !strings.Contains(f.Error, "version") {
		t.Fatal("legacy peer accepted")
	}
	q := start("work")
	q.Detach = true
	call(t, ctx, r, q)
	select {
	case <-startNotify:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	v := call(t, ctx, r, status).Server
	if v == nil || v.PID != os.Getpid() || v.Profile != "settings" || v.Version != "1.2.3" || v.IdleSeconds != 60 || v.Calls != 1 || v.Running != 1 || v.Workers != 0 {
		t.Fatal(v)
	}
	if _, err := r.Call(ctx, stop, host.Events{}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatal(err)
	}
	close(release)
	for busy(*call(t, ctx, r, status).Server) {
		time.Sleep(time.Millisecond)
	}
	if v := call(t, ctx, r, stop).Server; v == nil || busy(*v) {
		t.Fatal(v)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestIdleTimerAndClosingGate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	l := listener()
	s := &Server{settings: Settings{Idle: 10 * time.Millisecond}}
	go func() { done <- s.serve(ctx, l) }()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	}
	sub, end := context.WithCancel(ctx)
	defer end()
	gate := newLifecycle(s.settings, nil, end)
	gate.enter(host.Send)
	go gate.expire(sub)
	time.Sleep(time.Millisecond * 25)
	if sub.Err() != nil {
		t.Fatal("busy timed out")
	}
	gate.leave()
	<-sub.Done()
	if ctx.Err() != nil {
		t.Fatal("did not expire")
	}
	s.control, s.token = gate, secret()
	r := Remote{token: s.token, dial: func(context.Context) (net.Conn, error) {
		c, d := net.Pipe()
		go s.handle(ctx, d)
		return c, nil
	}}
	if _, err := r.Call(ctx, start("blocked"), host.Events{}); err == nil || !strings.Contains(err.Error(), "stopping") {
		t.Fatal(err)
	}
}

type waitingCatalog struct{ started chan context.Context }

func (w waitingCatalog) Call(ctx context.Context, _ host.Request, _ host.Events) (host.Response, error) {
	w.started <- ctx
	<-ctx.Done()
	return host.Response{}, ctx.Err()
}

func TestModelChecksReleaseOnDisconnectAndAllowShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	api := waitingCatalog{started: make(chan context.Context, 1)}
	s := &Server{token: secret(), api: api}
	l := listener()
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, l) }()
	r := Remote{dial: l.dial, token: s.token}
	for _, shutdown := range []bool{false, true} {
		client, closeClient := context.WithCancel(ctx)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			r.Call(client, host.Request{Op: host.CheckModels, Provider: "agy", Refresh: true}, host.Events{})
		}()
		var check context.Context
		select {
		case check = <-api.started:
		case <-ctx.Done():
			closeClient()
			t.Fatal(ctx.Err())
		}
		if shutdown {
			if v := call(t, ctx, r, host.Request{Op: host.Shutdown}).Server; v == nil || busy(*v) {
				t.Fatal(v)
			}
		}
		closeClient()
		<-ended
		<-check.Done()
		if ctx.Err() != nil {
			t.Fatal("background check still running")
		}
	}
	if err := <-done; err != nil || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
}

func TestBinaryUpdateRecyclesServerOnceIdle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var busyNow, updated atomic.Bool
	busyNow.Store(true)
	l := listener()
	s := &Server{
		token: secret(),
		api:   busyAPI{busy: busyNow.Load},
		settings: Settings{
			BinaryCheckTick: 5 * time.Millisecond,
			BinaryUpdated:   updated.Load,
		},
	}
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, l) }()
	updated.Store(true)
	time.Sleep(25 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("server exited while busy: %v", err)
	default:
	}
	busyNow.Store(false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("server did not recycle after becoming idle")
	}
}

type busyAPI struct{ busy func() bool }

func (b busyAPI) Call(context.Context, host.Request, host.Events) (host.Response, error) {
	return host.Response{}, nil
}

func (b busyAPI) Activity() (int, int) {
	if b.busy() {
		return 1, 0
	}
	return 0, 0
}
