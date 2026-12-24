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

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/upgrade"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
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
	s := usecase.Service{Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Outbox: db, Queues: db, Sessions: db, Memories: db, Agents: crashDriver{}, Now: time.Now}
	dir, _ := os.Getwd()
	_, _ = s.Send(context.Background(), usecase.Submit{Key: "crash", Project: dir, Text: "crash"}, agent.Hooks{})
	os.Exit(32)
}

func fakeCodex() int {
	args := os.Args[1:]
	if len(args) < 10 || strings.Join(args[2:10], " ") != `-c features.memories=false -c memories.generate_memories=false -c memories.use_memories=false -c history.persistence="none"` {
		return 30
	}
	args = append(args[:2:2], args[10:]...)
	for _, part := range []struct {
		flags    string
		optional bool
	}{
		{"-c features.plugins=false -c features.apps=false -c features.skill_mcp_dependency_install=false", false},
		{"-c features.hooks=false", true},
		{"-c skills.include_instructions=false -c skills.bundled.enabled=false", false},
	} {
		n := 2 + len(strings.Fields(part.flags))
		if len(args) >= n && strings.Join(args[2:n], " ") == part.flags {
			args = append(args[:2:2], args[n:]...)
		} else if !part.optional {
			return 30
		}
	}
	if len(args) == 8 && args[7] == `mcp_servers.hive.omit_tools_from=["deferred"]` && args[2] == "-c" && args[4] == "-c" && strings.HasPrefix(args[3], "mcp_servers.hive.command=") && strings.HasPrefix(args[5], `mcp_servers.hive.args=["mcp","serve","--session",`) {
		args = args[:2]
	}
	if strings.Join(args, " ") != "app-server --stdio" || os.Getenv("HIVE_TEST_SECRET") != "" || os.Getenv("HIVE_HOME") != "" {
		return 2
	}
	enc := json.NewEncoder(os.Stdout)
	s := bufio.NewScanner(os.Stdin)
	s.Buffer(nil, 2<<20)
	session := fmt.Sprintf("native-%d", os.Getpid())
	var history, configDir string
	var plan, planner bool
	for s.Scan() {
		var v struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Ephemeral         bool
				Capabilities      struct{ ExperimentalApi bool }
				CollaborationMode struct {
					Mode     string
					Settings struct{ Model string }
				}
				Sandbox, ApprovalPolicy, ApprovalsReviewer string
				Cwd, Model, Effort                         string
				Items                                      []struct{ Content []struct{ Text string } }
				ThreadID                                   string
				ExpectedTurnID                             string
				Input                                      []struct{ Text string }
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
		case "collaborationMode/list":
			plan = true
			reply(obj{"data": []obj{{"name": "Plan", "mode": "plan"}}})
		case "initialized":
			continue
		case "config/read":
			configDir = v.Params.Cwd
			reply(obj{"config": obj{"features": obj{"hooks": false, "plugins": false, "apps": false, "skill_mcp_dependency_install": false}, "mcp_servers": obj{}}})
		case "model/list":
			reply(obj{"data": []obj{{"id": "picker", "model": "remote-option", "displayName": "Remote option", "hidden": false}}, "nextCursor": nil})
		case "account/rateLimits/read":
			reply(obj{"accountId": "omit-this-user", "ordinaryUsageAllowed": false, "rateLimitResetCredits": obj{"availableCount": 0}, "rateLimits": obj{"limitId": "codex", "primary": obj{"windowDurationMins": 300, "usedPercent": 100}}})
		case "thread/start":
			if !v.Params.Ephemeral {
				return 27
			}
			planner = v.Params.Model == "planner-test"
			if planner && (plan || v.Params.Sandbox != "read-only" || v.Params.ApprovalPolicy != "on-request" ||
				configDir != v.Params.Cwd || !fakePlannerWorkspace(configDir)) {
				return 37
			}
			kind := map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite", "danger-full-access": "dangerFullAccess"}[v.Params.Sandbox]
			out := obj{"approvalPolicy": v.Params.ApprovalPolicy, "approvalsReviewer": v.Params.ApprovalsReviewer, "sandbox": obj{"type": kind, "networkAccess": false}, "thread": obj{"id": session, "ephemeral": true}}
			if plan {
				out["model"] = "plan-model"
			}
			reply(out)
		case "thread/inject_items":
			if len(v.Params.Items) != 1 || len(v.Params.Items[0].Content) != 1 {
				return 28
			}
			history = v.Params.Items[0].Content[0].Text
			reply(obj{})
		case "turn/start":
			if len(v.Params.Input) != 1 || v.Params.ThreadID != session {
				return 4
			}
			text := v.Params.Input[0].Text
			if plan {
				mode := v.Params.CollaborationMode
				if mode.Mode != "plan" || mode.Settings.Model != "plan-model" || !strings.Contains(text, agent.PlanGuide) {
					return 34
				}
				_, prompt, _ := strings.Cut(text, agent.PlanGuide)
				reply(obj{"turn": obj{"id": "t"}})
				notice("item/completed", obj{"turnId": "t", "item": obj{"type": "plan", "id": "plan", "text": "plan for " + prompt}})
				notice("turn/completed", obj{"turn": obj{"id": "t", "status": "completed"}})
				continue
			}
			if id, ok := strings.CutPrefix(text, "continue-"); ok && !strings.Contains(history, "echo hold-"+id) {
				return 29
			}
			if text == "inspect-file" && (!strings.HasPrefix(history, agent.ContextLabel) || !strings.Contains(history, `"files":[{"path":"a b.txt","first_line":2,"last_line":3,"comment":"review","text":"private-marker\n@claude\n"},{"path":"source","folder":true}]`) || strings.Contains(history, "not-selected")) {
				return 35
			}
			if text == "inspect-after" && (strings.Contains(history, "private-marker") || !strings.Contains(history, `"files":[{"path":"a b.txt","first_line":2,"last_line":3,"comment":"review"},{"path":"source","folder":true}]`)) {
				return 36
			}
			if text == "check-compact" && (!strings.Contains(history, `"earlier"`) || !strings.Contains(history, "echo last-group") || strings.Contains(history, "big-middle")) {
				return 32
			}
			if text == "crash" {
				return 5
			}
			if !awaitRelease(text) {
				return 6
			}
			reply(obj{"turn": obj{"id": "t"}})
			if text == "out-of-quota" {
				notice("account/rateLimits/updated", obj{"rateLimits": obj{"limitId": "codex", "primary": obj{"usedPercent": 100, "resetsAt": 4070908800, "windowDurationMins": 300}}})
				notice("turn/completed", obj{"turn": obj{"id": "t", "status": "failed", "error": obj{"message": "diagnostic-for-test", "codexErrorInfo": "usageLimitExceeded"}}})
				continue
			}
			if text == "tool-preview" {
				notice("item/started", obj{"turnId": "t", "item": obj{"type": "commandExecution", "id": "command-ephemeral", "command": "test-private\narg"}})
				notice("item/commandExecution/outputDelta", obj{"turnId": "t", "itemId": "command-ephemeral", "delta": "\033]bad-command\007preview text\nsecond line"})
				notice("item/completed", obj{"turnId": "t", "item": obj{"type": "commandExecution", "id": "command-ephemeral", "status": "completed", "exitCode": 0}})
			}
			if text == "await-direction" {
				continue
			}
			answer := "echo " + text
			if planner {
				if v.Params.Effort != "low" || history != "" {
					return 38
				}
				answer = fakeGoalDraft(text)
			}
			notice("item/agentMessage/delta", obj{"turnId": "t", "itemId": "msg", "delta": answer})
			notice("thread/tokenUsage/updated", obj{"turnId": "t", "tokenUsage": obj{"last": obj{"totalTokens": 12}, "total": obj{"totalTokens": 38, "inputTokens": 30, "cachedInputTokens": 10, "outputTokens": 8}, "modelContextWindow": 200000}})
			notice("turn/completed", obj{"turn": obj{"id": "t", "status": "completed"}})
		case "turn/steer":
			if v.Params.ExpectedTurnID != "t" || v.Params.ThreadID != session || len(v.Params.Input) != 1 {
				return 9
			}
			reply(obj{"turnId": "t"})
			notice("item/agentMessage/delta", obj{"turnId": "t", "itemId": "msg", "delta": "steered " + v.Params.Input[0].Text})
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
	// Running turns do not stop an upgrade. It goes on to inspect each CLI and
	// finds no updater for these fixtures.
	results(t, w.run(t, "", 1, "upgrade", "--json"), upgrade.Unsupported, upgrade.Unsupported, upgrade.Unsupported, upgrade.Unsupported)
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

	for i, c := range jobs {
		first := c.wait(t)

		if first.At.Thread != key(i) || first.Route != policy.Fresh || first.At.Target.Provider != names[i%len(names)] || first.Reply.Session != "" || first.Reply.Text != "echo hold-"+key(i) {
			t.Fatal(first)
		}
	}
	for i := range jobs {
		jobs[i] = w.startClient(t, ctx, "thread", "send", "--json", "--request-id", "more-"+key(i), key(i), "continue-"+key(i))
	}
	for i, c := range jobs {
		next := c.wait(t)
		if next.At.Thread != key(i) || next.Route != policy.Handoff || next.Reply.Session != "" || next.Reply.Text != "echo continue-"+key(i) {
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
	if bytes.Contains(data, []byte("native-")) {
		t.Fatal("temporary identity in journal")
	}
	if dirs, _ := filepath.Glob(filepath.Join(w.dir, "store", "agy-run-*")); len(dirs) != 0 {
		t.Fatal("profile left behind", dirs)
	}
	t.Logf("%d simultaneous sessions, %d hive resumes, %d commits", n, n, 4*n)
	raw = w.run(t, "次の質問\n", 0, "thread", "send", "--json", "A", "-")
	if !strings.Contains(raw, "\"route\":\"handoff\"") || !strings.Contains(raw, "echo 次の質問\\n") {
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
