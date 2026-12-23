package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type toolDriver func(context.Context, agent.Request, agent.Hooks) (agent.Result, error)

func (d toolDriver) Resolve(name, model string) (agent.Connection, error) {
	return agent.Connection{Target: policy.Target{Provider: name}, Resumable: true, Driver: d}, nil
}
func (d toolDriver) Run(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
	return d(ctx, r, h)
}

func TestLiveMemoryAcrossProcesses(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	ctx := t.Context()
	invoke(t, 1, "mcp")
	invoke(t, 1, "mcp", "serve", "--session", w.dir)
	invoke(t, 1, "memory", "auto", "--global", "on")
	invoke(t, 1, "memory", "auto", "maybe")
	invoke(t, 0, "memory", "auto", "--project", w.dir, "on")
	if log := invoke(t, 0, "memory", "list", "--project", w.dir); !strings.Contains(log, "Auto-memory") {
		t.Fatal(log)
	}
	dir := os.Getenv("HIVE_HOME")
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	binary := filepath.Join(w.bin, "hive")
	s := localService(db, dir, binary)
	var release func()
	var args []string
	s.Agents = toolDriver(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if !strings.Contains(r.Instructions, "memory_write") {
			t.Fatal("automatic update was not requested")
		}
		set, cleanup, err := (mcpdir.Binder{Home: dir, Executable: binary}).Bind(ctx, r, "codex", nil)
		if err != nil {
			t.Fatal(err)
		}
		release = cleanup
		t.Cleanup(release)
		args = set.Servers["hive"].Args
		invoke(t, 0, args...)
		in := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":1,"name":"rule","text":"run go test first"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_read","arguments":{"name":"rule"}}}`,
			`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"memory_search"}}`,
			`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"go test"}}}`,
			`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":2,"name":"secret","text":"token=sk-1234567890abcdef1234567890abcdef"}}}`,
			`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":2,"name":"bad\nname","text":"ok"}}}`,
			`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":2,"name":"empty","text":"   "}}}`,
			`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":2,"name":"huge","text":"` + strings.Repeat("note ", domain.ProjectMemoryLimit/5+1) + `"}}}`,
		}, "\n") + "\n"
		got := w.run(t, in, 0, args...)
		lines := strings.Split(strings.TrimSpace(got), "\n")
		if len(lines) != 10 {
			t.Fatalf("expected 10 replies, got %d:\n%s", len(lines), got)
		}
		if !strings.Contains(lines[2], `\"revision\":2`) || !strings.Contains(lines[2], `\"used\":21`) || !strings.Contains(lines[2], `\"limit\":131072`) || strings.Contains(lines[2], `"isError":true`) {
			t.Fatal("write reply:", lines[2])
		}
		if !strings.Contains(lines[3], "run go test first") || !strings.Contains(lines[3], `\"limit\":131072`) || strings.Contains(lines[3], `\"authors\"`) {
			t.Fatal("read reply:", lines[3])
		}
		if !strings.Contains(lines[4], `\"names\":{\"rule\":17}`) || strings.Contains(lines[4], "run go test first") || strings.Contains(lines[4], `\"authors\"`) {
			t.Fatal("empty search reply:", lines[4])
		}
		if !strings.Contains(lines[5], `\"notes\":{\"rule\":\"run go test first\"}`) || strings.Contains(lines[5], `\"authors\"`) {
			t.Fatal("filtered search reply:", lines[5])
		}
		if !strings.Contains(lines[6], "secret or credential") || strings.Contains(lines[6], "sk-1234567890abcdef") {
			t.Fatal("secret reply:", lines[6])
		}
		if !strings.Contains(lines[7], "Invalid note name") {
			t.Fatal("bad name reply:", lines[7])
		}
		if !strings.Contains(lines[8], "Empty or invalid note text") {
			t.Fatal("empty body reply:", lines[8])
		}
		if !strings.Contains(lines[9], "/131072 bytes") || !strings.Contains(lines[9], `\"replaces\"`) {
			t.Fatal("full reply:", lines[9])
		}
		if strings.Contains(got, r.Grant.Secret) {
			t.Fatal("grant secret leaked")
		}
		return agent.Result{Text: "saved"}, nil
	})
	c := usecase.Submit{Key: "task", Provider: "codex", Text: "remember", Project: w.dir}
	if _, err = s.Send(ctx, c, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	if err = serveTools(ctx, args[1:], strings.NewReader(""), io.Discard); !errors.Is(err, usecase.ErrToolDenied) {
		t.Fatal(err)
	}
	release()
	if _, err = os.Stat(args[3]); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var data domain.Memory
	v := invoke(t, 0, "memory", "show", "--project", w.dir, "--json", "rule")
	if err = json.Unmarshal([]byte(v), &data); err != nil || data.Notes["rule"] != "run go test first" || data.Authors["rule"].Provider != "codex" || data.Authors["rule"].Thread != "task" || data.Revision != 2 {
		t.Fatal(v, err)
	}
	invoke(t, 0, "memory", "auto", "--project", w.dir, "off")
	invoke(t, 0, "memory", "undo", "--project", w.dir)
	invoke(t, 1, "memory", "show", "--project", w.dir, "rule")
}

func TestLiveMemoryConsolidationProtectsManualNotes(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	ctx := t.Context()
	invoke(t, 0, "memory", "set", "--project", w.dir, "manual", "keep this user note")
	invoke(t, 0, "memory", "auto", "--project", w.dir, "on")
	dir := os.Getenv("HIVE_HOME")
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	binary := filepath.Join(w.bin, "hive")
	s := localService(db, dir, binary)
	s.Agents = toolDriver(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		set, cleanup, err := (mcpdir.Binder{Home: dir, Executable: binary}).Bind(ctx, r, "codex", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		args := set.Servers["hive"].Args
		in := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":2,"name":"draft-1","text":"use gofmt"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":3,"name":"manual","text":"hijacked"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":3,"name":"manual","text":"hijacked","replaces":["draft-1"]}}}`,
			`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":3,"name":"style","text":"use gofmt and go vet","replaces":["manual"]}}}`,
			`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"memory_write","arguments":{"revision":3,"name":"style","text":"use gofmt and go vet","replaces":["draft-1"]}}}`,
		}, "\n") + "\n"
		got := w.run(t, in, 0, args...)
		if strings.Count(got, "Cannot overwrite or remove user-authored or imported notes") != 3 || !strings.Contains(got, `\"revision\":4`) {
			t.Fatal(got)
		}
		return agent.Result{Text: "organized"}, nil
	})
	if _, err = s.Send(ctx, usecase.Submit{Key: "org", Provider: "codex", Text: "organize memory", Project: w.dir}, agent.Hooks{}); err != nil {
		t.Fatal(err)
	}
	var data domain.Memory
	v := invoke(t, 0, "memory", "list", "--project", w.dir, "--json")
	if err = json.Unmarshal([]byte(v), &data); err != nil || len(data.Notes) != 2 || data.Notes["manual"] != "keep this user note" || data.Notes["style"] != "use gofmt and go vet" {
		t.Fatal(v, err)
	}
	invoke(t, 0, "memory", "undo", "--project", w.dir)
	data = domain.Memory{}
	v = invoke(t, 0, "memory", "list", "--project", w.dir, "--json")
	if err = json.Unmarshal([]byte(v), &data); err != nil || len(data.Notes) != 2 || data.Notes["manual"] != "keep this user note" || data.Notes["draft-1"] != "use gofmt" {
		t.Fatal(v, err)
	}
}

func TestInvalidToolHome(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	b := mcpdir.Binder{Home: w.dir, Executable: filepath.Join(w.bin, "hive")}
	set, release, err := b.Bind(t.Context(), agent.Request{Key: "a", Grant: agent.Grant{Run: "a", Secret: "dummy"}}, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err = os.Chmod(w.dir, 0755); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, set.Servers["hive"].Args...)
}
func TestExternalProcessAndResumeBoundary(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "mcp", "add", "echo", "--", "/bin/cat")
	invoke(t, 0, "mcp", "add", "absent", "--env", "KEY=UNSET_HIVE_TEST", "--", "/bin/cat")
	dir := os.Getenv("HIVE_HOME")
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exe := filepath.Join(w.bin, "hive")
	s := localService(db, dir, exe)
	s.Agents = toolDriver(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key == "third" {
			if r.Grant.Secret != "" || r.Upstreams != nil || r.ResumeID != "" {
				t.Fatal("previous configuration reused")
			}
			return agent.Result{}, nil
		}
		if r.Upstreams == nil || len(r.Upstreams.Servers) != 1 {
			t.Fatal(r.Key)
		}
		set, release, err := (mcpdir.Binder{Home: dir, Executable: exe}).Bind(ctx, r, "codex", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		args := set.Servers["echo"].Args
		input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n"
		if got := w.run(t, input, 0, args...); got != input {
			t.Fatal(got)
		}
		if r.Key == "second" && r.ResumeID != "external" {
			t.Fatal(r.ResumeID)
		}
		return agent.Result{Session: "external", Text: "OK"}, nil
	})
	q := usecase.Submit{Key: "first", Provider: "codex", Project: w.dir, Text: "one"}
	for i, want := range []policy.Route{policy.Fresh, policy.Resume, policy.Handoff} {
		if i == 2 {
			invoke(t, 0, "mcp", "disable", "echo")
		}
		q.Key = []string{"first", "second", "third"}[i]
		got, err := s.Send(t.Context(), q, agent.Hooks{})
		if err != nil || got.Turn.Route != want || !strings.Contains(got.Turn.ToolWarning, "UNSET_HIVE_TEST") {
			t.Fatal(got, err, want)
		}
		q.Project, q.Thread = "", "first"
	}
}
