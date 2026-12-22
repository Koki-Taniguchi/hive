package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type driver func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (d driver) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	return d(ctx, r, h)
}
func (d driver) Resolve(p, m string) (agent.Connection, error) {
	return agent.Connection{Driver: d, Resumable: true, Target: policy.Target{Provider: "fake", Model: m}}, nil
}

func newHost(t *testing.T, d driver) (*host.Local, *journal.DB, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "db")
	j, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	api := host.NewServer(t.Context(), host.Bind(&usecase.Service{Tx: j, Locks: j, Threads: j, Conversation: j, Receipts: j, Sessions: j, Outbox: j, Queues: j, Memories: j, Agents: d, Now: time.Now}), nil)
	t.Cleanup(func() { api.Close() })
	return api, j, dir
}

func setup(t *testing.T, d driver) (context.Context, Remote) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	api, _, _ := newHost(t, d)
	s := &Server{api: api, token: secret()}
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	return ctx, Remote{token: s.token, dial: func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		wg.Go(func() { s.handle(ctx, b) })
		return a, nil
	}}
}

func start(key string) host.Request {
	return host.Request{Op: host.Send, Submit: usecase.Submit{Key: key, Project: "/tmp", Text: "hello"}}
}
func call(t *testing.T, ctx context.Context, r host.Executor, q host.Request) host.Response {
	t.Helper()
	v, err := r.Call(ctx, q, host.Events{})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func TestConcurrentDetachedTurns(t *testing.T) {
	var n atomic.Int32
	finish := make(chan struct{})
	started := make(chan string, 2)
	ctx, r := setup(t, func(c context.Context, req agent.Request, h agent.Hooks) (agent.Result, error) {
		n.Add(1)
		started <- req.Key
		if h.Ask(req.Key, "tool", "must be denied") {
			t.Error("granted without client")
		}
		select {
		case <-c.Done():
			return agent.Result{}, c.Err()
		case <-finish:
			return agent.Result{Text: req.Key}, nil
		}
	})
	for _, key := range []string{"a", "b"} {
		q := start(key)
		q.Detach = true
		v := call(t, ctx, r, q)
		if v.Accepted == nil || v.Accepted.Key != key || v.Accepted.Thread != key {
			t.Fatal(v)
		}
		select {
		case id := <-started:
			if id != key {
				t.Fatal(id)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	list := call(t, ctx, r, host.Request{Op: host.List}).Threads
	if len(list) != 2 || list[0].Active != list[0].ID || list[1].Active != list[1].ID {
		t.Fatal(list)
	}
	v := call(t, ctx, r, start("a")).Outcome
	if !v.Replayed || v.Turn.Status != domain.Running {
		t.Fatal(v)
	}
	for _, q := range []host.Request{
		{Op: host.Stop, Thread: "a", Key: "b"},
		{Op: host.Configure, Thread: "a", Model: "x"},
		{Op: host.Clear, Thread: "b"},
	} {
		if _, err := r.Call(ctx, q, host.Events{}); err == nil {
			t.Fatal("accepted invalid operation", q)
		}
	}
	call(t, ctx, r, host.Request{Op: host.Stop, Thread: "a", Key: "a"})
	waitFor := func(id string, want domain.Status) {
		t.Helper()
		for {
			v := call(t, ctx, r, host.Request{Op: host.Show, Thread: id}).Timeline
			if v.Thread.Active == "" {
				if len(v.Turns) != 1 || v.Turns[0].Status != want {
					t.Fatal(v)
				}
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	waitFor("a", domain.Interrupted)
	close(finish)
	waitFor("b", domain.Completed)
	if n.Load() != 2 {
		t.Fatal(n.Load())
	}
}

func TestAuthenticationAndConfirmation(t *testing.T) {
	var called atomic.Int32
	ctx, r := setup(t, func(ctx context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
		called.Add(1)
		h.Write("first")
		if !h.Ask(q.Key, "read", "file") || h.Ask(q.Key, "read", "again") {
			t.Error("bad decision")
		}
		h.Write("second")
		return agent.Result{Text: "firstsecond"}, nil
	})
	wrong := r
	wrong.token = secret()
	if _, err := wrong.Call(ctx, start("x"), host.Events{}); err == nil || called.Load() != 0 || strings.Contains(err.Error(), r.token) {
		t.Fatal(err)
	}
	var text, active string
	v, err := r.Call(ctx, start("x"), host.Events{
		Started: func(id, key string) { active = id + key },
		Text:    func(delta string) { text += delta },
		Confirm: func(ctx context.Context, a agent.Approval) agent.Decision {
			return agent.Decision{Allow: active == "xx" && a.Run == "x" && a.Details == "file"}
		},
	})
	if err != nil || v.Outcome.Turn.Reply.Text != text || text != "firstsecond" || called.Load() != 1 {
		t.Fatal(v, text, err)
	}
}

func TestLostClientAndWrongChallengeFailClosed(t *testing.T) {
	for _, mode := range []string{"eof", "nonce"} {
		t.Run(mode, func(t *testing.T) {
			done := make(chan bool, 1)
			ctx, r := setup(t, func(c context.Context, q agent.Request, h agent.Hooks) (agent.Result, error) {
				approved := h.Ask(q.Key, "action", "x")
				done <- (approved || c.Err() != nil)
				return agent.Result{Text: "safe"}, nil
			})
			c, err := r.dial(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			e := json.NewEncoder(c)
			if err := e.Encode(command{Version: version, Token: r.token, Request: start("r")}); err != nil {
				t.Fatal(err)
			}
			in := bufio.NewScanner(c)
			if !in.Scan() || !in.Scan() {
				t.Fatal(in.Err())
			}
			if mode == "nonce" {
				if err := e.Encode(answer{Nonce: "stale", Allow: true}); err != nil {
					t.Fatal(err)
				}
			}
			c.Close()
			select {
			case bad := <-done:
				if bad {
					t.Fatal("granted or cancelled without cause")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestUnixLifecycle(t *testing.T) {
	api, db, dir := newHost(t, nil)
	if r, err := Connect(dir); err != nil || r != nil {
		t.Fatal(r, err)
	}
	if len(filepath.Join(dir, socketFile)) >= 104 {
		// Shorten the path without crossing the private directory boundary.
		dir, _ = os.MkdirTemp("/tmp", "hv-")
		if dir == "" {
			t.Fatal("short path required")
		}
		defer os.RemoveAll(dir)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, dir, db, api) }()
	for {
		select {
		case err := <-done:
			if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
				t.Skipf("unix bind prohibited: %v", err)
			}
			t.Fatal(err)
		case <-time.After(2 * time.Millisecond):
			// Serve publishes the token before binding. Wait for the socket
			// permissions to be set before testing a ready endpoint.
			fi, err := os.Lstat(filepath.Join(dir, socketFile))
			if os.IsNotExist(err) || err == nil && fi.Mode().Perm() != 0600 {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			r, err := Connect(dir)
			if err != nil || r == nil {
				t.Fatal(r, err)
			}
			call(t, ctx, r, host.Request{Op: host.List})
			if err := Serve(ctx, dir, db, api); err == nil {
				t.Fatal("second server started")
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if r, err := Connect(dir); err != nil || r != nil {
				t.Fatal(r, err)
			}
			return
		}
	}
}

func TestGoalSendCannotSilentlyDowngrade(t *testing.T) {
	q := start("goal")
	q.Submit.Shadow, q.Submit.InitialGoal = true, "No push"
	// A legacy server ignores unknown fields, but refuses unknown operations.
	a, b := net.Pipe()
	r := Remote{dial: func(context.Context) (net.Conn, error) { return a, nil }}
	go func() {
		defer b.Close()
		var cmd command
		if json.NewDecoder(b).Decode(&cmd) == nil && cmd.Request.Op != host.Send {
			json.NewEncoder(b).Encode(frame{Error: "unknown operation"})
		}
	}()
	if _, err := r.Call(t.Context(), q, host.Events{}); err == nil || !strings.Contains(err.Error(), "cannot save goals") {
		t.Fatalf("legacy server: %v", err)
	}
	ctx, modern := setup(t, func(_ context.Context, req agent.Request, _ agent.Hooks) (agent.Result, error) {
		if !strings.Contains(req.Prompt, "No push") {
			t.Errorf("goal missing: %q", req.Prompt)
		}
		return agent.Result{Text: "ok"}, nil
	})
	call(t, ctx, modern, q)
	v := call(t, ctx, modern, host.Request{Op: host.Status, Thread: "goal"})
	if v.Status.Thread.Goal != "No push" || v.Status.Thread.GoalRevision != 1 {
		t.Fatal(v.Status)
	}
}

func TestGoalControlsRequireAnAwareServer(t *testing.T) {
	var wg sync.WaitGroup
	defer wg.Wait()
	legacy := Remote{dial: func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		wg.Go(func() {
			defer b.Close()
			var cmd command
			if err := json.NewDecoder(b).Decode(&cmd); err != nil {
				t.Error(err)
				return
			}
			// This v6 peer knows pinned goals but silently drops the newer flags.
			switch cmd.Request.Op {
			case host.Send, host.Enqueue, "send_with_goal":
				json.NewEncoder(b).Encode(frame{Result: &host.Response{Output: string(cmd.Request.Op)}})
			default:
				json.NewEncoder(b).Encode(frame{Error: "unknown operation"})
			}
		})
		return a, nil
	}}
	plain := start("plain")
	plain.Submit.Shadow = true
	pinned := plain
	pinned.Submit.InitialGoal = "Run tests"
	if got := call(t, t.Context(), legacy, plain).Output; got != "send" {
		t.Fatal(got)
	}
	if got := call(t, t.Context(), legacy, pinned).Output; got != "send_with_goal" {
		t.Fatal(got)
	}
	clearGoal := plain
	clearGoal.Submit.InitialGoalCleared = true
	repair := plain
	repair.Submit.Project, repair.Submit.Thread, repair.Submit.SkipAutoGoal = "", "thread", true
	queued := repair
	queued.Op = host.Enqueue
	for _, q := range []host.Request{clearGoal, repair, queued} {
		if _, err := legacy.Call(t.Context(), q, host.Events{}); err == nil || !strings.Contains(err.Error(), "cannot apply goal settings") {
			t.Fatal(q, err)
		}
		s := &Server{token: secret(), api: stubExecutor(func(_ context.Context, got host.Request, _ host.Events) (host.Response, error) {
			if got.Op != q.Op || got.Submit != q.Submit {
				t.Errorf("goal controls lost: got %+v, want %+v", got, q)
			}
			return host.Response{}, nil
		})}
		modern := Remote{token: s.token, dial: func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			wg.Go(func() { s.handle(t.Context(), b) })
			return a, nil
		}}
		call(t, t.Context(), modern, q)
	}
}

func TestGoalNoticesAndDecisionsThroughIPC(t *testing.T) {
	s := &Server{token: secret(), api: stubExecutor(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.ResolveGoal:
			if q.Accept == nil || q.Expected == nil || *q.Expected != 2 || q.Thread != "g" {
				return host.Response{}, errors.New("missing goal decision")
			}
			return host.Response{Output: map[bool]string{true: "accepted", false: "rejected"}[*q.Accept]}, nil
		case host.Send:
			if h.Goal == nil || !q.Submit.Shadow {
				return host.Response{}, errors.New("missing notice subscription")
			}
			if q.Submit.Key != "early" {
				h.Started(q.Submit.Key, q.Submit.Key)
			}
			h.Goal("Fix tests", "", 1)
			if q.Submit.Key == "stale" {
				h.Goal("Stale", "Old proposal", 1)
			} else {
				h.Goal("Fix tests and docs", "Scope expanded", 2)
			}
			if q.Submit.Key == "extra" {
				h.Goal("Extra", "Unexpected", 3)
			}
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{GoalNotice: "Fix tests and docs", GoalReason: "Scope expanded", GoalRevision: 2}}}, nil
		}
		return host.Response{}, errors.New("unexpected request")
	})}
	var wg sync.WaitGroup
	defer wg.Wait()
	r := Remote{token: s.token, dial: func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		wg.Go(func() { s.handle(t.Context(), b) })
		return a, nil
	}}
	for _, tc := range []struct {
		key   string
		count int
	}{{"g", 2}, {"early", 0}, {"stale", 1}, {"extra", 2}} {
		q := start(tc.key)
		q.Submit.Shadow = true
		var count uint64
		res, err := r.Call(t.Context(), q, host.Events{Goal: func(notice, reason string, revision uint64) {
			count++
			if count != revision || count == 1 && (notice != "Fix tests" || reason != "") || count == 2 && (notice != "Fix tests and docs" || reason != "Scope expanded") {
				t.Fatal(count, notice, reason, revision)
			}
		}})
		if int(count) != tc.count || (err == nil) != (tc.key == "g") {
			t.Fatal(tc, count, err)
		}
		if err == nil && (res.Outcome.Turn.GoalRevision != 2 || res.Outcome.Turn.GoalNotice != "Fix tests and docs" || res.Outcome.Turn.GoalReason != "Scope expanded") {
			t.Fatal(res)
		}
	}
	for accept, want := range map[bool]string{true: "accepted", false: "rejected"} {
		q := host.Request{Op: host.ResolveGoal, Thread: "g", Accept: &accept, Expected: new(uint64(2))}
		if got := call(t, t.Context(), r, q).Output; got != want {
			t.Fatal(got)
		}
	}
}
