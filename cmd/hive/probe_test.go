package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/infra/stdio"
	"github.com/Koki-Taniguchi/hive/internal/provider"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Opt-in integration check. Only a small allowlist of protocol setup
// packets can reach installed CLIs. No model turn is forwarded.
func TestInstalledCLIs(t *testing.T) {
	if os.Getenv("HIVE_TEST_INSTALLED") != "1" {
		t.Skip("run make probe to test installed CLIs")
	}
	for _, test := range []string{"claude", "codex", "agy", "pi", "claude/plan", "codex/plan"} {
		name, _, plan := strings.Cut(test, "/")
		t.Run(test, func(t *testing.T) {
			if _, err := exec.LookPath(name); err != nil {
				t.Skip("not installed")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			root := t.TempDir()
			for _, sub := range []string{"work", "tmp", ".codex", ".claude", ".pi/agent"} {
				if err := os.MkdirAll(filepath.Join(root, sub), 0700); err != nil {
					t.Fatal(err)
				}
			}
			// Exercise the process-local overrides even when the profile asks
			// for saved history and automatic memory.
			cfg := filepath.Join(root, ".codex", "config.toml")
			const existing = "[features]\nmemories=true\n[history]\npersistence=\"save-all\"\n[memories]\nuse_memories=true\ngenerate_memories=true\n"
			if name == "codex" {
				if err := os.WriteFile(cfg, []byte(existing), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store := filepath.Join(root, "hive")
			db, err := journal.Open(store)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			exe, err := filepath.Abs("../../bin/hive")
			if err != nil {
				t.Fatal(err)
			}
			service := localService(db, store, exe)
			service.Upstreams = nil
			service.Agents = toolDriver(func(context.Context, agent.Request, agent.Hooks) (agent.Result, error) {
				return agent.Result{Text: probeText()}, nil
			})
			work := filepath.Join(root, "work")
			start := usecase.Submit{Key: "seed", Provider: "pi", Project: work, Text: "Synthetic local handoff test."}
			if _, err := service.Send(ctx, start, agent.Hooks{}); err != nil {
				t.Fatal(err)
			}
			env := []string{"PATH=" + os.Getenv("PATH"), "LANG=en_US.UTF-8", "HOME=" + root, "TMPDIR=" + filepath.Join(root, "tmp"), "CODEX_HOME=" + filepath.Join(root, ".codex"), "CLAUDE_CONFIG_DIR=" + filepath.Join(root, ".claude"), "PI_CODING_AGENT_DIR=" + filepath.Join(root, ".pi", "agent")}
			check := &installedProbe{store: store, plan: plan}
			reg := provider.New(check, env)
			reg.Tools = mcpdir.Binder{Home: store, Executable: exe}
			service.Agents = reg
			if !plan && name != "agy" {
				check.models = true
				got, err := service.Models(ctx, work, name, true)
				check.models = false
				if err != nil || got.Refresh != "updated" && !(name == "pi" && got.Refresh == "no_data") {
					t.Fatal("model discovery", err, got.Refresh)
				}
				cached, err := service.Models(ctx, work, name, false)
				if err != nil || !reflect.DeepEqual(got.Options, cached.Options) || !got.At.Equal(cached.At) {
					t.Fatal("model cache", err)
				}
				t.Logf("model discovery %s, %d choices including Default", got.Refresh, len(got.Options))
			}
			r, err := service.Send(ctx, usecase.Submit{Plan: plan, Thread: "seed", Key: "probe", Provider: name, Text: "Not sent to the model.", HistoryBudget: 1024, MCP: name == "codex"}, agent.Hooks{})
			if err != nil || !check.stopped || plan != r.Turn.Plan || !r.Turn.Excerpt || r.Turn.Reply.Session != "" || r.Turn.Failure != stopBeforePrompt.Error() {
				t.Fatalf("initialization did not reach the expected boundary: %v %q", err, r.Turn.Failure)
			}
			if name == "codex" {
				if data, err := os.ReadFile(cfg); err != nil || string(data) != existing {
					t.Fatal("CLI profile changed", err)
				}
			}
			err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if strings.HasSuffix(d.Name(), ".jsonl") && path != filepath.Join(store, "transactions.jsonl") || strings.HasPrefix(d.Name(), "mcp-run-") || strings.HasPrefix(d.Name(), "agy-run-") {
					return errors.New("provider session or temporary profile left behind")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func probeText() string { return "先頭" + strings.Repeat("😀中\n", 4800) + "末尾" }

var stopBeforePrompt = errors.New("stopped at model boundary for local test")

type installedProbe struct {
	models  bool
	plan    bool
	store   string
	stopped bool
}

func (p *installedProbe) Exchange(ctx context.Context, c provider.Launch, run func(provider.Wire) error) error {
	switch c.Binary {
	case "claude":
		if !slices.Contains(c.Args, "--no-session-persistence") {
			return errors.New("persistence flag missing")
		}
		if p.models {
			if !slices.Contains(c.Args, "--strict-mcp-config") {
				return errors.New("model lookup inherited external tools")
			}
		} else if !p.plan {
			c.Args = append(c.Args, "--strict-mcp-config", "--setting-sources", "")
		} else if !slices.Contains(c.Args, "plan") || !slices.Contains(c.Args, "--strict-mcp-config") || !slices.Contains(c.Args, "Read,Grep,Glob,AskUserQuestion") {
			return errors.New("missing plan flags")
		}
		c.Env = append(c.Env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	case "agy":
		if !c.TemporaryAgy {
			return errors.New("missing isolation")
		}
	case "pi":
		if !slices.Contains(c.Args, "--no-session") {
			return errors.New("persistence flag missing")
		}
	}
	return (stdio.Process{PrivateDir: p.store}).Exchange(ctx, c, func(w provider.Wire) error {
		return run(&probeWire{Wire: w, probe: p, cli: c.Binary})
	})
}

type probeWire struct {
	provider.Wire
	probe    *installedProbe
	cli      string
	injected bool
}

func (w *probeWire) Send(packet any) error {
	var msg struct {
		Method, Type string
		Request      struct{ Subtype string }
		Params       struct {
			ThreadID          string
			CollaborationMode struct {
				Mode     string
				Settings struct{ Model string }
			}
			Ephemeral bool
			Items     []json.RawMessage
		}
	}
	raw, err := json.Marshal(packet)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return err
	}
	if w.probe.models {
		if w.cli == "codex" && slices.Contains([]string{"initialize", "initialized", "model/list"}, msg.Method) ||
			w.cli == "claude" && msg.Type == "control_request" && msg.Request.Subtype == "initialize" ||
			w.cli == "pi" && msg.Type == "get_available_models" {
			return w.Wire.Send(packet)
		}
		return errors.New("unexpected model lookup packet blocked")
	}
	switch w.cli {
	case "codex":
		switch msg.Method {
		case "initialize", "initialized":
			return w.Wire.Send(packet)
		case "collaborationMode/list", "config/read":
			if w.probe.plan {
				return w.Wire.Send(packet)
			}
		case "thread/start":
			if msg.Params.Ephemeral {
				return w.Wire.Send(packet)
			}
		case "thread/inject_items":
			if len(msg.Params.Items) == 1 && strings.Contains(string(msg.Params.Items[0]), "omitted_bytes") {
				w.injected = true
				return w.Wire.Send(packet)
			}
		case "turn/start":
			m := msg.Params.CollaborationMode
			if w.probe.plan != (m.Mode == "plan") || w.probe.plan && m.Settings.Model == "" {
				return errors.New("missing or unexpected plan preset")
			}
			if !w.injected {
				return errors.New("history was not injected")
			}
			if err := w.inspectCodex(msg.Params.ThreadID); err != nil {
				return err
			}
			return w.stop()
		}
	case "claude":
		if msg.Type == "control_request" && msg.Request.Subtype == "initialize" {
			return w.Wire.Send(packet)
		}
		if msg.Type == "user" {
			return w.stop()
		}
	case "agy":
		if msg.Method == "initialize" {
			return w.Wire.Send(packet)
		}
		if msg.Method == "session/new" {
			matches, err := filepath.Glob(filepath.Join(w.probe.store, "agy-run-*", "antigravity-cli", "log", "acp-server-*.log"))
			if err != nil || len(matches) != 1 {
				return errors.New("agy profile location could not be verified")
			}
			return w.stop()
		}
	case "pi":
		if msg.Type == "get_state" {
			return w.Wire.Send(packet)
		}
		if msg.Type == "prompt" {
			return w.stop()
		}
	}
	return errors.New("unexpected outbound packet blocked")
}

func (w *probeWire) stop() error {
	w.probe.stopped = true
	return stopBeforePrompt
}

// This is a separate RPC stream after initialization, before turn/start.
// Caller-supplied text, paths, model calls and external MCPs are excluded.
func (w *probeWire) inspectCodex(id string) error {
	type object = map[string]any
	seq := 100
	call := func(method string, params object, out any) error {
		seq++
		if err := w.Wire.Send(object{"method": method, "params": params, "id": seq}); err != nil {
			return err
		}
		for {
			var msg struct {
				ID     int
				Method string
				Result json.RawMessage
			}
			if err := w.Wire.Receive(&msg); err != nil {
				return err
			}
			if msg.Method != "" || msg.ID != seq {
				continue
			}
			if json.Unmarshal(msg.Result, out) != nil {
				return fmt.Errorf("%s failed", method)
			}
			return nil
		}
	}
	var state struct {
		Config struct {
			Features map[string]any
			History  map[string]any
			Memories map[string]any
		}
	}
	if err := call("config/read", object{}, &state); err != nil {
		return err
	}
	conf := state.Config
	if conf.Features["memories"] != false || conf.History["persistence"] != "none" || conf.Memories["use_memories"] != false || conf.Memories["generate_memories"] != false {
		return errors.New("history or automatic memory settings not acknowledged")
	}
	var list struct{ Data []struct{ ID string } }
	if err := call("thread/list", object{}, &list); err != nil {
		return err
	}
	if list.Data == nil {
		return errors.New("missing thread list")
	}
	for _, th := range list.Data {
		if th.ID == id {
			return errors.New("temporary thread was listed")
		}
	}
	type serverInfo struct {
		Name  string
		Tools object
	}
	var tools struct{ Data []serverInfo }
	if err := call("mcpServerStatus/list", object{}, &tools); err != nil {
		return err
	}
	if !slices.ContainsFunc(tools.Data, func(server serverInfo) bool {
		return server.Name == "hive" && server.Tools["thread_read"] != nil
	}) {
		return errors.New("thread_read unavailable")
	}
	var b strings.Builder
	for range 10 {
		args := object{"request": "seed", "role": "assistant", "byte_offset": b.Len()}
		var v struct {
			Content []struct{ Text string }
			IsError bool
		}
		if err := call("mcpServer/tool/call", object{"threadId": id, "server": "hive", "tool": "thread_read", "arguments": args}, &v); err != nil {
			return err
		}
		var page struct {
			Text string
			Next *int `json:"next_byte_offset"`
		}
		if v.IsError || len(v.Content) != 1 || json.Unmarshal([]byte(v.Content[0].Text), &page) != nil {
			return errors.New("invalid MCP read")
		}
		b.WriteString(page.Text)
		if page.Next == nil {
			break
		}
		if *page.Next != b.Len() {
			return errors.New("wrong byte offset")
		}
	}
	if b.String() != probeText() {
		return errors.New("could not reconstruct the original message")
	}
	return nil
}
