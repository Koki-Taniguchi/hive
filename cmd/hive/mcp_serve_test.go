package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const (
	mcpHello = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	mcpList     = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	mcpDelegate = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delegate_task","arguments":{"target":"codex","task":"review"}}}` + "\n"
)

type planDriver struct{ toolDriver }

func (d planDriver) Resolve(name, model string) (agent.Connection, error) {
	c, err := d.toolDriver.Resolve(name, model)
	c.Capabilities.Plan = true
	return c, err
}

// Run one turn with the hive tools served by this process, as the daemon does.
func ownedTurn(t *testing.T, w workspace, prepare func(*usecase.Service), in usecase.Submit, run func(*usecase.Service, mcpdir.Binder, agent.Request)) {
	t.Helper()
	dir := os.Getenv("HIVE_HOME")
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exe := filepath.Join(w.bin, "hive")
	s := localService(db, dir, exe)
	if prepare != nil {
		prepare(s)
	}
	s.Agents = planDriver{func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		run(s, mcpdir.Binder{Home: dir, Executable: exe, Own: ownTools(s)}, r)
		return agent.Result{Text: "complete"}, nil
	}}
	in.Key, in.Project = "root", w.dir
	if in.Provider == "" {
		in.Provider = "claude"
	}
	if _, err := s.Send(t.Context(), in, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
}

func bindTools(t *testing.T, b mcpdir.Binder, r agent.Request) (*agent.ToolSet, func()) {
	t.Helper()
	set, release, err := b.Bind(t.Context(), r, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return set, release
}

func TestToolsWithoutJournalAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "memory", "auto", "--project", w.dir, "on")
	invoke(t, 0, "mcp", "add", "echo", "--", "/bin/cat")
	ownedTurn(t, w, nil, usecase.Submit{Text: "remember"}, func(s *usecase.Service, b mcpdir.Binder, r agent.Request) {
		set, _ := bindTools(t, b, r)
		older := b
		older.Own = nil
		fallback, _ := bindTools(t, older, r)
		data := filepath.Join(b.Home, "transactions.jsonl")
		// The owner keeps its descriptor. Any other process fails to open it.
		if err := os.Chmod(data, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(data, 0600)
		w.run(t, "", 1, fallback.Servers["hive"].Args...)
		w.run(t, "", 1, fallback.Servers["echo"].Args...)
		write := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":1,"name":"rule","text":"run go test first"}}}` + "\n"
		if got := w.run(t, mcpHello+mcpList+write, 0, set.Servers["hive"].Args...); !strings.Contains(got, `"name":"memory_write"`) || !strings.Contains(got, `\"revision\":2`) || strings.Contains(got, r.Grant.Secret) {
			t.Error(got)
		}
		var clients sync.WaitGroup
		for range 2 {
			clients.Go(func() {
				read := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_read","arguments":{"name":"rule"}}}` + "\n"
				if got := w.run(t, mcpHello+mcpList+read, 0, set.Servers["hive"].Args...); !strings.Contains(got, "run go test first") {
					t.Error(got)
				}
			})
		}
		clients.Wait()
		ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
		if got := w.run(t, ping, 0, set.Servers["echo"].Args...); got != ping {
			t.Error(got)
		}
		if err := os.Chmod(data, 0600); err != nil {
			t.Fatal(err)
		}
		if got := w.run(t, mcpHello+mcpList, 0, fallback.Servers["hive"].Args...); !strings.Contains(got, `"name":"memory_write"`) {
			t.Error("older owner", got)
		}
		if got := w.run(t, ping, 0, fallback.Servers["echo"].Args...); got != ping {
			t.Error("older owner", got)
		}
	})
}

type earlyRelease struct {
	usecase.Locks
	thread string
	drop   func()
}

func (l *earlyRelease) TryThreadLock(ctx context.Context, id string) (func(), bool, error) {
	release, ok, err := l.Locks.TryThreadLock(ctx, id)
	if ok && id == l.thread && l.drop == nil {
		l.drop = release
	}
	return release, ok, err
}

// The lock check runs in the process that holds the lock. It must still tell
// a live turn from one that is only recorded as running.
func TestOwnerRefusesLostTurnsAndForeignGrants(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	locks := &earlyRelease{thread: "root"}
	prepare := func(s *usecase.Service) { locks.Locks, s.Locks = s.Locks, locks }
	var args []string
	ownedTurn(t, w, prepare, usecase.Submit{Text: "read", MCP: true}, func(s *usecase.Service, b mcpdir.Binder, r agent.Request) {
		foreign := r
		foreign.Grant.Secret = "guess"
		other, _ := bindTools(t, b, foreign)
		if got := w.run(t, mcpHello+mcpList, 1, other.Servers["hive"].Args...); got != "" {
			t.Error(got)
		}
		replaced, _ := bindTools(t, b, r)
		data, _ := json.Marshal(foreign.Grant)
		if err := os.WriteFile(filepath.Join(replaced.Servers["hive"].Args[3], "grant.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		if got := w.run(t, mcpHello+mcpList, 1, replaced.Servers["hive"].Args...); got != "" {
			t.Error("accepted a replaced grant", got)
		}
		set, _ := bindTools(t, b, r)
		args = set.Servers["hive"].Args
		in, requests := io.Pipe()
		replies, out := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- serveTools(t.Context(), args[1:], in, out) }()
		lines := bufio.NewScanner(replies)
		ask := func(want string) {
			t.Helper()
			if _, err := io.WriteString(requests, mcpList); err != nil || !lines.Scan() || !strings.Contains(lines.Text(), want) {
				t.Fatal(err, lines.Text())
			}
		}
		if _, err := io.WriteString(requests, mcpHello); err != nil || !lines.Scan() {
			t.Fatal(err)
		}
		ask(`"tools":[`)
		locks.drop()
		ask("Turn unavailable")
		if err := serveTools(t.Context(), args[1:], strings.NewReader(""), io.Discard); err == nil {
			t.Error("connected without the thread lock")
		}
		requests.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	if err := serveTools(t.Context(), args[1:], strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("connected to a completed turn")
	}
}

func TestDelegationThroughOwner(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	submit := usecase.Submit{Text: "ask @codex for review", Delegate: true}
	ownedTurn(t, w, nil, submit, func(s *usecase.Service, b mcpdir.Binder, r agent.Request) {
		// A reply over 1 MB arrives after the client closed its requests.
		// Concurrent sessions keep their own delegate.
		var sessions sync.WaitGroup
		for i := range 2 {
			body := strings.Repeat(fmt.Sprint("<", i), 1<<20)
			delegate := agent.Delegate(func(ctx context.Context, a agent.ToolInput) (agent.Child, error) {
				select {
				case <-ctx.Done():
					return agent.Child{}, ctx.Err()
				case <-time.After(1200 * time.Millisecond):
					return agent.Child{Thread: a.Task, Text: body}, nil
				}
			})
			bound := r
			bound.Delegate = &delegate
			set, _ := bindTools(t, b, bound)
			sessions.Go(func() {
				got := strings.Split(w.run(t, mcpHello+mcpDelegate, 0, set.Servers["hive"].Args...), "\n")
				var reply struct {
					Result struct{ Content []struct{ Text string } }
				}
				var child agent.Child
				if len(got) != 3 || json.Unmarshal([]byte(got[1]), &reply) != nil || len(reply.Result.Content) != 1 ||
					json.Unmarshal([]byte(reply.Result.Content[0].Text), &child) != nil || child.Thread != "review" || child.Text != body {
					t.Error("large reply", i, len(got))
				}
			})
		}
		sessions.Wait()
		if s.Relay != nil {
			t.Error("shared delegate")
		}

		started, ended := make(chan struct{}, 1), make(chan error, 1)
		blocking := agent.Delegate(func(ctx context.Context, _ agent.ToolInput) (agent.Child, error) {
			started <- struct{}{}
			<-ctx.Done()
			ended <- ctx.Err()
			return agent.Child{}, ctx.Err()
		})
		r.Delegate = &blocking
		set, release := bindTools(t, b, r)
		for _, ending := range []string{"client", "turn"} {
			client := w.cmd(t.Context(), set.Servers["hive"].Args...)
			client.Stdin = strings.NewReader(mcpHello + mcpDelegate)
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}
			<-started
			begin := time.Now()
			if ending == "client" {
				_ = client.Process.Kill()
			} else {
				release()
			}
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) || ending == "turn" && time.Since(begin) > time.Second {
					t.Error(ending, err, time.Since(begin))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("call survived the end of its", ending)
			}
			_ = client.Wait()
		}
		if _, err := os.Stat(set.Servers["hive"].Args[3]); !os.IsNotExist(err) {
			t.Error(err)
		}
	})
}

func TestPlanTurnUsesOwner(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	invoke(t, 0, "memory", "auto", "--project", w.dir, "on")
	ownedTurn(t, w, nil, usecase.Submit{Text: "outline", Plan: true}, func(s *usecase.Service, b mcpdir.Binder, r agent.Request) {
		if !r.Plan || r.Delegate != nil || r.Upstreams != nil {
			t.Error("plan request", r.Plan)
		}
		set, _ := bindTools(t, b, r)
		got := w.run(t, mcpHello+mcpList, 0, set.Servers["hive"].Args...)
		if len(set.Servers) != 1 || !strings.Contains(got, `"name":"memory_read"`) || strings.Contains(got, `"name":"memory_write"`) || strings.Contains(got, `"name":"delegate_task"`) {
			t.Error(got)
		}
	})
}

// A CLI that starts while the user types can list the tools at once, but it
// can call them only after the turn has brought its own grant.
func TestPreparedToolsWaitForTheTurn(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	ownedTurn(t, w, nil, usecase.Submit{Text: "read", MCP: true}, func(s *usecase.Service, b mcpdir.Binder, r agent.Request) {
		b.OwnLater = ownToolsLater(s)
		early := r
		early.Delegate, early.Prompt = nil, ""
		early.Grant = agent.Grant{Run: r.Key, Secret: "placeholder"}
		set, activate, release, err := b.Prepare(t.Context(), early, "codex", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		read := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"thread_read","arguments":{}}}` + "\n"
		call := func() string { return w.run(t, mcpHello+mcpList+read, 0, set.Servers["hive"].Args...) }
		if got := call(); !strings.Contains(got, `"name":"thread_read"`) || !strings.Contains(got, `"isError":true`) {
			t.Fatal(got)
		}
		for _, change := range []func(*agent.Request){
			func(r *agent.Request) { r.Grant.Run = "other" },
			func(r *agent.Request) { r.Grant.Secret = "" },
			func(r *agent.Request) { r.Access.Write = !r.Access.Write },
			func(r *agent.Request) { r.Upstreams = &agent.Upstreams{} },
		} {
			other := r
			change(&other)
			if activate(other) == nil {
				t.Fatal("activated for a different turn")
			}
		}
		foreign := r
		foreign.Grant.Secret = "wrong"
		if err := activate(foreign); err != nil {
			t.Fatal(err)
		}
		if got := w.run(t, mcpHello+mcpList+read, 1, set.Servers["hive"].Args...); strings.Contains(got, "thread_read") {
			t.Fatal("accepted a foreign grant", got)
		}
		if err := activate(r); err != nil {
			t.Fatal(err)
		}
		if got := call(); !strings.Contains(got, `"isError":false`) || strings.Contains(got, r.Grant.Secret) {
			t.Fatal(got)
		}
		release()
		w.run(t, mcpHello, 1, set.Servers["hive"].Args...)
		if _, _, _, err := (mcpdir.Binder{Home: b.Home, Executable: b.Executable}).Prepare(t.Context(), early, "codex", nil); err == nil {
			t.Fatal("prepared tools without an owner")
		}
	})
}
