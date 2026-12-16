package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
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
	if provider == "pi" {
		session = "/fixture/" + session
	}
	for _, key := range []string{"--resume", "--session"} {
		if i := slices.Index(os.Args, key); i >= 0 {
			session = os.Args[i+1]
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
			return "echo " + text
		}
		switch provider {
		case "claude":
			switch q["type"] {
			case "control_request":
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
				session = q["params"].(obj)["sessionId"].(string)
				result(obj{})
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
				send(obj{"type": "response", "id": q["id"], "success": true, "data": obj{"sessionFile": session}})
			case "prompt":
				text := echo(q["message"])
				send(obj{"type": "response", "id": q["id"], "success": true})
				send(obj{"type": "message_end", "message": obj{"role": "assistant", "content": []obj{{"type": "text", "text": text}}}})
				send(obj{"type": "agent_settled"})
			default:
				return 17
			}
		default:
			return 18
		}
	}
}
