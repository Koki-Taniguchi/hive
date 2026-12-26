package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// idleCLI answers like an app-server or ACP process, one goroutine per side.
type idleCLI struct {
	mu      sync.Mutex
	calls   int
	methods []string
	prompts []string
	replies []string // answers to requests from the CLI
	hold    string   // method that never gets a reply
	quit    string   // the process exits after this method
	extra   string   // sent after the session exists
	ask     string   // sent at the start of the turn
}

type idleWire struct {
	ctx context.Context
	cli *idleCLI
	out chan string
	end chan struct{}
}

func (l *idleCLI) Exchange(ctx context.Context, _ Launch, run func(Wire) error) error {
	l.mu.Lock()
	l.calls++
	l.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return run(&idleWire{ctx: ctx, cli: l, out: make(chan string, 16), end: make(chan struct{})})
}

func (l *idleCLI) seen() (int, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls, strings.Join(l.methods, " ")
}

func (w *idleWire) Receive(v any) error {
	select {
	case line := <-w.out:
		return json.Unmarshal([]byte(line), v)
	default:
	}
	select {
	case line := <-w.out:
		return json.Unmarshal([]byte(line), v)
	case <-w.end:
		return io.ErrUnexpectedEOF
	case <-w.ctx.Done():
		return io.ErrUnexpectedEOF
	}
}

func (w *idleWire) request() {
	if w.cli.ask != "" {
		w.out <- w.cli.ask
	}
}

func (w *idleWire) Send(v any) error {
	data, _ := json.Marshal(v)
	var q struct {
		ID     json.RawMessage
		Method string
		Params struct {
			Input, Prompt []struct{ Text string }
		}
		Type    string
		Message struct{ Content string }
	}
	if err := json.Unmarshal(data, &q); err != nil {
		return err
	}
	w.cli.mu.Lock()
	defer w.cli.mu.Unlock()
	if q.Method == "" && (q.Type == "control_request" || q.Type == "user") {
		q.Method = q.Type
	}
	if q.Method == "" {
		w.cli.replies = append(w.cli.replies, string(data))
		return nil
	}
	w.cli.methods = append(w.cli.methods, q.Method)
	for _, v := range append(q.Params.Input, q.Params.Prompt...) {
		w.cli.prompts = append(w.cli.prompts, v.Text)
	}
	if q.Type == "user" {
		w.cli.prompts = append(w.cli.prompts, q.Message.Content)
	}
	if q.Method == w.cli.hold {
		return nil
	}
	reply := func(result string) { w.out <- fmt.Sprintf(`{"id":%s,"result":%s}`, q.ID, result) }
	switch q.Method {
	case "control_request":
		w.out <- `{"type":"control_response","response":{"subtype":"success","request_id":"init"}}`
		w.out <- `{"type":"system","subtype":"commands_changed","session_id":"s"}`
		w.out <- `{"type":"control_request","request_id":"early","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{}}}`
	case "user":
		w.request()
		w.out <- `{"type":"assistant","session_id":"s","message":{"model":"m","content":[{"type":"text","text":"done"}]}}`
		w.out <- `{"type":"result","subtype":"success","session_id":"s","result":"done"}`
	case "initialize":
		reply(`{"protocolVersion":1}`)
	case "config/read":
		reply(`{"config":{"features":{"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{}}}`)
	case "thread/start":
		reply(`{"model":"m","approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"s","ephemeral":true}}`)
	case "session/new":
		reply(`{"sessionId":"s"}`)
	case "thread/inject_items":
		reply(`{}`)
	case "turn/start":
		reply(`{"turn":{"id":"t"}}`)
		w.request()
		w.out <- `{"method":"item/agentMessage/delta","params":{"threadId":"s","turnId":"t","itemId":"i","delta":"done"}}`
		w.out <- `{"method":"turn/completed","params":{"threadId":"s","turn":{"id":"t","status":"completed"}}}`
	case "session/prompt":
		w.request()
		w.out <- `{"method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}}`
		reply(`{"stopReason":"end_turn","usage":{"totalTokens":3}}`)
	}
	if (q.Method == "thread/start" || q.Method == "session/new") && w.cli.extra != "" {
		w.out <- w.cli.extra
	}
	if q.Method == w.cli.quit {
		w.cli.quit = ""
		close(w.end)
	}
	return nil
}

func idleDriver(t *testing.T, cli *idleCLI, name string, tools ToolBinder) (adapter, *Idle) {
	t.Helper()
	reg := New(cli, nil)
	reg.Tools, reg.Idle = tools, &Idle{}
	conn, err := reg.Resolve(name, "")
	if err != nil {
		t.Fatal(err)
	}
	return conn.Driver.(adapter), reg.Idle
}

func TestPreparedCLIRunsTheNextTurn(t *testing.T) {
	for name, want := range map[string][2]string{
		"codex":  {"initialize initialized config/read thread/start", " thread/inject_items turn/start"},
		"agy":    {"initialize session/new", " session/prompt"},
		"claude": {"control_request", " user"},
	} {
		synctest.Test(t, func(t *testing.T) {
			cli := &idleCLI{extra: `{"id":9,"method":"mcpServer/elicitation/request","params":{}}`}
			box := &toolbox{}
			d, idle := idleDriver(t, cli, name, box)
			r := request()
			r.Prompt, r.Access = "", policy.Tools{Enabled: true}
			r.Grant = agent.Grant{Run: "guess", Secret: "placeholder"}
			d.Prepare(r)
			d.Prepare(r) // one CLI is enough
			synctest.Wait()
			if calls, methods := cli.seen(); calls != 1 || methods != want[0] || len(cli.replies) != 1 {
				t.Fatal(name, calls, methods, cli.replies)
			}
			r.Prompt, r.Context = "hello", "earlier"
			r.Grant = agent.Grant{Run: r.Key, Secret: "real"}
			var streamed string
			got, err := d.Run(t.Context(), r, agent.Hooks{Text: func(s string) { streamed += s }})
			if err != nil || got.Text != "done" || streamed != "done" || got.Session != "" || name != "agy" && got.Usage.Model != "m" {
				t.Fatal(name, got, streamed, err)
			}
			calls, methods := cli.seen()
			if calls != 1 || methods != want[0]+want[1] || len(cli.prompts) != 1 || !strings.HasSuffix(cli.prompts[0], "hello") || box.turn.Grant != r.Grant {
				t.Fatal(name, calls, methods, cli.prompts, box.turn.Grant)
			}
			idle.Close()
			if !box.closed.Load() {
				t.Fatal("kept the tools of a finished turn")
			}
			// A prepared CLI serves one turn only.
			if _, err := d.Run(t.Context(), r, agent.Hooks{}); err != nil {
				t.Fatal(err)
			}
			if calls, _ := cli.seen(); calls != 2 {
				t.Fatal(calls)
			}
		})
	}
}

// A turn that cannot use the prepared CLI must run as if there were none.
func TestTurnStartsItsOwnCLI(t *testing.T) {
	for name, tt := range map[string]struct {
		cli    *idleCLI
		box    *toolbox
		change func(*agent.Request)
		wait   time.Duration
	}{
		"effort":     {change: func(r *agent.Request) { r.Effort = policy.EffortHigh }},
		"directory":  {change: func(r *agent.Request) { r.Dir = "/other" }},
		"access":     {change: func(r *agent.Request) { r.Access.Write = true }},
		"exited":     {cli: &idleCLI{quit: "thread/start"}},
		"no session": {cli: &idleCLI{quit: "initialize"}},
		"expired":    {wait: idleLimit + time.Second},
		"refused":    {box: &toolbox{refuse: io.ErrClosedPipe}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if tt.cli == nil {
					tt.cli = &idleCLI{}
				}
				if tt.box == nil {
					tt.box = &toolbox{}
				}
				d, idle := idleDriver(t, tt.cli, "codex", tt.box)
				defer idle.Close()
				r := request()
				r.Grant = agent.Grant{Run: r.Key, Secret: "s"}
				d.Prepare(r)
				synctest.Wait()
				time.Sleep(tt.wait)
				if tt.change != nil {
					tt.change(&r)
				}
				got, err := d.Run(t.Context(), r, agent.Hooks{})
				if calls, _ := tt.cli.seen(); err != nil || got.Text != "done" || calls != 2 || len(tt.cli.prompts) != 1 {
					t.Fatal(got, err, calls, tt.cli.prompts)
				}
			})
		})
	}
}

func TestStoppingAnAdoptedTurn(t *testing.T) {
	for _, hold := range []string{"thread/start", "turn/start"} {
		synctest.Test(t, func(t *testing.T) {
			cli := &idleCLI{hold: hold}
			d, idle := idleDriver(t, cli, "codex", nil)
			d.Prepare(request())
			synctest.Wait()
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			if _, err := d.Run(ctx, request(), agent.Hooks{}); !errors.Is(err, context.Canceled) {
				t.Fatal(hold, err)
			}
			if calls, _ := cli.seen(); calls != 1 {
				t.Fatal("restarted a stopped turn")
			}
			idle.Close()
		})
	}
	// Claude never reports its connectors.
	synctest.Test(t, func(t *testing.T) {
		d, idle := idleDriver(t, &idleCLI{}, "claude", nil)
		defer idle.Close()
		r := request()
		r.Connectors = []agent.Connector{{ID: driveURL}}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if _, err := d.Run(ctx, r, agent.Hooks{}); err == nil || ctx.Err() == nil {
			t.Fatal(err)
		}
	})
	// A CLI that hangs during its own setup is given up.
	synctest.Test(t, func(t *testing.T) {
		cli := &idleCLI{hold: "initialize"}
		d, idle := idleDriver(t, cli, "codex", nil)
		d.Prepare(request())
		time.Sleep(openTimeout + time.Second)
		synctest.Wait()
		if len(idle.runs) != 0 {
			t.Fatal("kept a CLI that never started")
		}
	})
}

func TestIdleCLIsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli := &idleCLI{}
		d, idle := idleDriver(t, cli, "codex", nil)
		prepare := func(dir string) {
			r := request()
			r.Dir = dir
			d.Prepare(r)
			synctest.Wait()
		}
		for i := range idleRuns + 2 {
			prepare(fmt.Sprintf("/%d", i))
		}
		var dirs []string
		for _, run := range idle.runs {
			dirs = append(dirs, strings.Split(run.key, `"`)[3])
		}
		if !slices.Equal(dirs, []string{"/2", "/3", "/4"}) {
			t.Fatal(dirs)
		}
		idle.Close()
		prepare("/late")
		if calls, _ := cli.seen(); calls != idleRuns+2 || len(idle.runs) != 0 {
			t.Fatal(calls, idle.runs)
		}
	})
}

func TestOnlyOrdinaryTurnsArePrepared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli := &idleCLI{}
		for name, change := range map[string]func(*agent.Request){
			"plan":      func(r *agent.Request) { r.Plan = true },
			"read only": func(r *agent.Request) { r.ReadOnly = true },
			"quick":     func(r *agent.Request) { r.Quick = true },
			"resume":    func(r *agent.Request) { r.ResumeID = "native" },
			"model":     func(r *agent.Request) { r.Model = "--flag" },
			"no bridge": func(r *agent.Request) { r.Grant.Secret = "s" },
		} {
			d, idle := idleDriver(t, cli, "codex", nil)
			r := request()
			change(&r)
			d.Prepare(r)
			synctest.Wait()
			if calls, _ := cli.seen(); calls != 0 {
				t.Fatal(name)
			}
			idle.Close()
		}
		pi, _ := idleDriver(t, cli, "pi", nil)
		pi.Prepare(request())
		d, idle := idleDriver(t, cli, "codex", &toolbox{err: io.ErrClosedPipe})
		r := request()
		r.Grant.Secret = "s"
		d.Prepare(r)
		synctest.Wait()
		if calls, _ := cli.seen(); calls != 0 || len(idle.runs) != 0 {
			t.Fatal(calls)
		}
	})
}

// chattyCLI never stops sending once the turn has started.
type chattyCLI struct{ *idleCLI }

type chattyWire struct{ *idleWire }

func (l chattyCLI) Exchange(ctx context.Context, c Launch, run func(Wire) error) error {
	return l.idleCLI.Exchange(ctx, c, func(w Wire) error { return run(chattyWire{w.(*idleWire)}) })
}

func (w chattyWire) Receive(v any) error {
	if _, methods := w.cli.seen(); strings.HasSuffix(methods, "turn/start") && len(w.out) == 0 {
		return json.Unmarshal([]byte(`{"method":"unread"}`), v)
	}
	return w.idleWire.Receive(v)
}

// The pump holds a message that nobody reads any more. synctest fails if its
// goroutine is still blocked at the end.
func TestThePumpEndsWithItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := New(chattyCLI{&idleCLI{}}, nil)
		reg.Idle = &Idle{}
		conn, _ := reg.Resolve("codex", "")
		conn.Driver.(adapter).Prepare(request())
		synctest.Wait()
		if got, err := conn.Driver.Run(t.Context(), request(), agent.Hooks{}); err != nil || got.Text != "done" {
			t.Fatal(got, err)
		}
		reg.Idle.Close()
	})
}

// The turn arrives without the servers that the CLI was started with.
func TestAdoptedTurnKeepsHivesServer(t *testing.T) {
	for name, ask := range map[string]string{
		"claude": claudeAsk("mcp__hive__service_call"),
		"agy":    `{"id":"r","method":"session/request_permission","params":{"sessionId":"s","toolCall":{"name":"mcp_hive_service_call","title":"Run","rawInput":{}},"options":[{"kind":"allow_once","optionId":"Y"}]}}`,
		"codex":  `{"id":"r","method":"mcpServer/elicitation/request","params":{"threadId":"s","turnId":"t","serverName":"hive","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"service_call","tool_params":{}}}}`,
	} {
		synctest.Test(t, func(t *testing.T) {
			cli := &idleCLI{ask: ask}
			d, idle := idleDriver(t, cli, name, &toolbox{})
			defer idle.Close()
			r := request()
			r.Grant = agent.Grant{Run: r.Key, Secret: "s"}
			d.Prepare(r)
			synctest.Wait()
			if _, err := d.Run(t.Context(), r, agent.Hooks{}); err != nil {
				t.Fatal(name, err)
			}
			replies := strings.Join(cli.replies, "")
			if calls, _ := cli.seen(); calls != 1 || !strings.Contains(replies, `"allow"`) && !strings.Contains(replies, `"Y"`) && !strings.Contains(replies, `"accept"`) {
				t.Fatal(name, calls, replies)
			}
		})
	}
}
