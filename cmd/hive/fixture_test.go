package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// Every fixture must reach the barrier before any answer can be returned.
// Exclusive creation also detects duplicate submissions from another process.
func awaitRelease(prompt string) bool {
	if !strings.HasPrefix(prompt, "hold-") {
		return true
	}
	if filepath.Base(prompt) != prompt {
		return false
	}
	file, err := os.OpenFile(prompt, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false
	}
	file.Close()
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("release"); err == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// Minimal successful exchanges for the concurrency test. The protocol tests
// in internal/provider check the individual messages in detail.
func fakeConversation(provider string) int {
	read := json.NewDecoder(os.Stdin)
	write := json.NewEncoder(os.Stdout)
	type obj = map[string]any
	session := fmt.Sprintf("native-%d", os.Getpid())
	if slices.Contains(os.Args, "--resume") || slices.Contains(os.Args, "--session") {
		return 31
	}
	switch provider {
	case "pi":
		if !slices.Contains(os.Args, "--no-session") || slices.Contains(os.Args, "--session-dir") {
			return 32
		}
	case "claude":
		if !slices.Contains(os.Args, "--no-session-persistence") || os.Getenv("CLAUDE_CODE_SKIP_PROMPT_HISTORY") != "1" || os.Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY") != "1" {
			return 33
		}
	case "agy":
		if slices.Equal(os.Args[1:], []string{"usage", "--json"}) {
			fmt.Fprintln(os.Stdout, `{
  "status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":0.4}]}]}}
 }`)
			return 0
		}
		i := slices.Index(os.Args, "--gemini-dir")
		if i < 0 || i+1 == len(os.Args) {
			return 34
		}
		run := filepath.Join(os.Getenv("HOME"), os.Args[i+1])
		if filepath.Dir(run) != filepath.Join(os.Getenv("HOME"), "store") || !strings.HasPrefix(filepath.Base(run), "agy-run-") {
			return 35
		}
		data := filepath.Join(run, "antigravity-cli")
		if os.Mkdir(filepath.Join(data, "log"), 0700) != nil || os.WriteFile(filepath.Join(data, "log", "acp-server-test.log"), nil, 0600) != nil {
			return 36
		}
		if os.WriteFile(filepath.Join(data, "history.jsonl"), []byte("temporary\n"), 0600) != nil {
			return 36
		}
	}
	for {
		var q obj
		if read.Decode(&q) != nil {
			return 0
		}
		send := func(v obj) {
			if write.Encode(v) != nil {
				os.Exit(12)
			}
		}
		result := func(v obj) { send(obj{"jsonrpc": "2.0", "id": q["id"], "result": v}) }
		echo := func(raw any) string {
			text, ok := raw.(string)
			if !ok || !awaitRelease(text) {
				os.Exit(13)
			}
			if prior, current, wrapped := strings.Cut(text, "\n\nCurrent user message:\n"); wrapped && strings.HasPrefix(text, agent.ContextLabel) {
				if id, ok := strings.CutPrefix(current, "continue-"); ok && !strings.Contains(prior, "echo hold-"+id) {
					os.Exit(37)
				}
				text = current
			} else if strings.HasPrefix(text, "continue-") {
				os.Exit(38)
			}
			return "echo " + text
		}
		switch provider {
		case "claude":
			switch q["type"] {
			case "control_request":
				if q["request"].(obj)["subtype"] == "get_usage" {
					send(obj{"type": "control_response", "response": obj{"request_id": q["request_id"], "subtype": "success", "response": obj{"rate_limits_available": true, "rate_limits": nil}}})
					continue
				}
				send(obj{"type": "control_response", "response": obj{"request_id": q["request_id"], "subtype": "success"}})
			case "user":
				send(obj{"type": "result", "subtype": "success", "session_id": session, "result": echo(q["message"].(obj)["content"])})
			default:
				return 14
			}
		case "agy":
			switch q["method"] {
			case "initialize":
				result(obj{"protocolVersion": 1, "agentCapabilities": obj{"sessionCapabilities": obj{"resume": obj{}}}})
			case "session/new":
				result(obj{"sessionId": session})
			case "session/resume":
				return 39
			case "session/prompt":
				p := q["params"].(obj)
				if session != p["sessionId"] {
					return 15
				}
				prompt := p["prompt"].([]any)[0].(obj)
				update := obj{"sessionUpdate": "agent_message_chunk", "content": obj{"type": "text", "text": echo(prompt["text"])}}
				send(obj{"jsonrpc": "2.0", "method": "session/update", "params": obj{"sessionId": session, "update": update}})
				result(obj{"stopReason": "end_turn"})
			default:
				return 16
			}
		case "pi":
			switch q["type"] {
			case "get_state":
				send(obj{"type": "response", "id": q["id"], "command": "get_state", "success": true, "data": obj{"sessionId": "transient", "messageCount": 0, "pendingMessageCount": 0}})
			case "prompt":
				text := echo(q["message"])
				send(obj{"type": "response", "id": q["id"], "success": true})
				if q["message"] == "await-direction" {
					continue
				}
				send(obj{"type": "message_end", "message": obj{"role": "assistant", "content": []obj{{"type": "text", "text": text}}}})
				send(obj{"type": "agent_settled"})
			case "steer":
				send(obj{"type": "response", "id": q["id"], "command": "steer", "success": true, "data": obj{"disposition": "queued"}})
				send(obj{"type": "message_end", "message": obj{"role": "assistant", "content": []obj{{"type": "text", "text": "steered " + q["message"].(string)}}}})
				send(obj{"type": "agent_settled"})
			default:
				return 17
			}
		default:
			return 18
		}
	}
}
