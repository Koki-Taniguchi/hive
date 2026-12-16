package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/infra/journal"
	"hive/internal/policy"
	"hive/internal/upgrade"
	"hive/internal/usecase"
)

// Re-exec the test binary as hive, each CLI, or an updater. PATH contains no real providers.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "claude", "agy", "pi":
		if len(os.Args) > 1 && os.Args[1] == "update" {
			os.Exit(fakeUpgrade())
		}
		os.Exit(fakeConversation(filepath.Base(os.Args[0])))
	case "brew":
		os.Exit(fakeUpgrade())
	case "hive":
		if os.Getenv("HIVE_TEST_CRASH") == "1" {
			crashAfterAdmission()
		}
		main()
		return
	case "codex":
		os.Exit(fakeCodex())
	}
	os.Exit(m.Run())
}

type crashDriver struct{}

func (crashDriver) Resolve(p, m string) (agent.Connection, error) {
	return agent.Connection{Target: policy.Target{Provider: "codex"}, Driver: crashDriver{}}, nil
}
func (crashDriver) Run(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
	os.Exit(29) // no defers, no unlock, no completion
	return agent.Result{}, errors.New("unreachable")
}
func crashAfterAdmission() {
	path, _ := home()
	db, err := journal.Open(path)
	if err != nil {
		os.Exit(31)
	}
	s := usecase.Service{Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Outbox: db, Sessions: db, Memories: db, Agents: crashDriver{}, Now: time.Now}
	dir, _ := os.Getwd()
	_, _ = s.Send(context.Background(), usecase.Submit{Key: "crash", Project: dir, Text: "crash"}, agent.Hooks{})
	os.Exit(32)
}

func fakeCodex() int {
	if strings.Join(os.Args[1:], " ") != "app-server --stdio" || os.Getenv("HIVE_TEST_SECRET") != "" || os.Getenv("HIVE_HOME") != "" {
		return 2
	}
	enc := json.NewEncoder(os.Stdout)
	s := bufio.NewScanner(os.Stdin)
	s.Buffer(nil, 2<<20)
	session := fmt.Sprintf("native-%d", os.Getpid())
	for s.Scan() {
		var v struct {
			ID     int
			Method string
			Params struct {
				ThreadID string
				Input    []struct{ Text string }
			}
		}
		if json.Unmarshal(s.Bytes(), &v) != nil {
			return 3
		}
		type obj = map[string]any
		reply := func(x obj) { _ = enc.Encode(obj{"id": v.ID, "result": x}) }
		notice := func(method string, p obj) {
			p["threadId"] = session
			_ = enc.Encode(obj{"method": method, "params": p})
		}
		switch v.Method {
		case "initialize":
			reply(obj{"userAgent": "fake"})
		case "initialized":
			continue
		case "thread/resume", "thread/start":
			if v.Method == "thread/resume" {
				session = v.Params.ThreadID
			}
			reply(obj{"thread": obj{"id": session}})
		case "thread/inject_items":
			reply(obj{})
		case "turn/start":
			if len(v.Params.Input) != 1 || v.Params.ThreadID != session {
				return 4
			}
			text := v.Params.Input[0].Text
			if text == "crash" {
				return 5
			}
			if !awaitRelease(text) {
				return 6
			}
			reply(obj{"turn": obj{"id": "t"}})
			notice("item/agentMessage/delta", obj{"turnId": "t", "itemId": "msg", "delta": "echo " + text})
			notice("thread/tokenUsage/updated", obj{"turnId": "t", "tokenUsage": obj{"last": obj{"totalTokens": 12}, "total": obj{"totalTokens": 38}, "modelContextWindow": 200000}})
			notice("turn/completed", obj{"turn": obj{"id": "t", "status": "completed"}})
		default:
			return 8
		}
	}
	return 0
}

type workspace struct{ bin, dir string }

func setup(t *testing.T) workspace {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := workspace{filepath.Join(path, "bin"), path}
	if err := os.Mkdir(w.bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hive", "codex"} {
		if err := os.Symlink(exe, filepath.Join(w.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return w
}
func (w workspace) cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, filepath.Join(w.bin, "hive"), args...)
	c.Dir = w.dir
	c.Env = []string{"PATH=" + w.bin, "HOME=" + w.dir, "HIVE_HOME=" + filepath.Join(w.dir, "store"), "HIVE_TEST_SECRET=do-not-forward", "GORACE=atexit_sleep_ms=0"}
	return c
}
func (w workspace) run(t *testing.T, in string, exit int, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := w.cmd(ctx, args...)
	cmd.Stdin = strings.NewReader(in)
	var logs bytes.Buffer
	cmd.Stderr = &logs
	out, err := cmd.Output()
	if ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit {
		t.Fatalf("%v: %v\n%s\n%s", args, err, out, logs.String())
	}
	return string(out)
}

type clientProcess struct {
	cmd       *exec.Cmd
	out, logs bytes.Buffer
}

func (w workspace) startClient(t *testing.T, ctx context.Context, args ...string) *clientProcess {
	t.Helper()
	c := &clientProcess{cmd: w.cmd(ctx, args...)}
	c.cmd.Stdout = &c.out
	c.cmd.Stderr = &c.logs
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c.cmd.ProcessState == nil {
			_ = c.cmd.Process.Kill()
			_ = c.cmd.Wait()
		}
	})
	return c
}

func (c *clientProcess) wait(t *testing.T) domain.Turn {
	t.Helper()
	var outcome usecase.Outcome
	if err := c.cmd.Wait(); err != nil || json.Unmarshal(c.out.Bytes(), &outcome) != nil || outcome.Turn.Status != domain.Completed || outcome.Replayed {
		t.Fatal(c.cmd.Args, err, c.out.String(), c.logs.String())
	}
	return outcome.Turn
}

func TestConcurrentProcesses(t *testing.T) {
	w := setup(t)
	names := []string{"codex", "claude", "agy", "pi"}
	for _, name := range names[1:] {
		if err := os.Symlink(filepath.Join(w.bin, "codex"), filepath.Join(w.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	n := 8
	if os.Getenv("HIVE_TEST_STRESS") == "1" {
		n = 16
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	key := func(i int) string { return string(rune('A' + i)) }
	args := func(i int) []string {
		return []string{"thread", "start", "--json", "--provider", names[i%len(names)], "--request-id", key(i), "hold-" + key(i)}
	}
	jobs := make([]*clientProcess, n)
	for i := range jobs {
		jobs[i] = w.startClient(t, ctx, args(i)...)
	}
	release := filepath.Join(w.dir, "release")
	// Let any surviving fixture processes leave the barrier on a failed test.
	defer os.WriteFile(release, nil, 0600)
	for i := range jobs {
		for {
			if _, err := os.Stat(filepath.Join(w.dir, "hold-"+key(i))); err == nil {
				break
			}
			select {
			case <-time.After(5 * time.Millisecond):
			case <-ctx.Done():
				t.Fatalf("session %s did not reach the barrier", key(i))
			}
		}
	}
	var list []domain.Thread
	raw := w.run(t, "", 0, "thread", "list", "--json")
	if json.Unmarshal([]byte(raw), &list) != nil || len(list) != n {
		t.Fatal(raw)
	}
	for _, v := range list {
		if v.Active == "" || v.Active != v.ID {
			t.Fatal(v)
		}
	}
	results(t, w.run(t, "", 1, "upgrade", "--json"), upgrade.Busy, upgrade.Busy, upgrade.Busy, upgrade.Busy)
	w.run(t, "", 1, "thread", "clear", "A")
	w.run(t, "", 1, "thread", "send", "--json", "A", "blocked")
	raw = w.run(t, "", 0, args(0)...)
	var replay usecase.Outcome
	if json.Unmarshal([]byte(raw), &replay) != nil || !replay.Replayed || replay.Turn.Status != domain.Running {
		t.Fatal(raw)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	sessions := make([]string, n)
	for i, c := range jobs {
		first := c.wait(t)
		sessions[i] = first.Reply.Session
		if first.At.Thread != key(i) || first.Route != policy.Fresh || first.At.Target.Provider != names[i%len(names)] || sessions[i] == "" || first.Reply.Text != "echo hold-"+key(i) {
			t.Fatal(first)
		}
	}
	for i := range jobs {
		jobs[i] = w.startClient(t, ctx, "thread", "send", "--json", "--request-id", "more-"+key(i), key(i), "continue-"+key(i))
	}
	for i, c := range jobs {
		next := c.wait(t)
		if next.At.Thread != key(i) || next.Route != policy.Resume || next.Reply.Session != sessions[i] || next.Reply.Text != "echo continue-"+key(i) {
			t.Fatal(next)
		}
	}
	// Idle threads omit the active field. Decode into a fresh slice.
	list = nil
	raw = w.run(t, "", 0, "thread", "list", "--json")
	if json.Unmarshal([]byte(raw), &list) != nil || len(list) != n {
		t.Fatal(raw)
	}
	for _, v := range list {
		if v.Active != "" || v.Head != 2 {
			t.Fatal(v)
		}
	}
	data, err := os.ReadFile(filepath.Join(w.dir, "store", "transactions.jsonl"))
	if err != nil || bytes.Count(data, []byte("\n")) != 4*n {
		t.Fatal("expected one reservation and one completion per turn", err)
	}
	t.Logf("%d simultaneous sessions, %d resumes, %d commits", n, n, 4*n)
	raw = w.run(t, "次の質問\n", 0, "thread", "send", "--json", "A", "-")
	if !strings.Contains(raw, "\"route\":\"resume\"") || !strings.Contains(raw, "echo 次の質問\\n") {
		t.Fatal(raw)
	}
	raw = w.run(t, "", 0, "usage", "--json", "A")
	if !strings.Contains(raw, "\"session_tokens\":38") || !strings.Contains(raw, "\"context\":12") {
		t.Fatal(raw)
	}
}

func TestCrashAndReopen(t *testing.T) {
	w := setup(t)
	child := w.cmd(t.Context())
	child.Env = append(child.Env, "HIVE_TEST_CRASH=1")
	if err := child.Run(); err == nil || child.ProcessState == nil || child.ProcessState.ExitCode() != 29 {
		t.Fatal(err)
	}
	raw := w.run(t, "", 130, "thread", "start", "--request-id", "crash", "--json", "crash")
	if !strings.Contains(raw, `"status":"interrupted"`) || !strings.Contains(raw, `"replayed":true`) {
		t.Fatal(raw)
	}
	raw = w.run(t, "", 0, "thread", "send", "--json", "crash", "follow")
	if !strings.Contains(raw, `"route":"handoff"`) {
		t.Fatal(raw)
	}
}
