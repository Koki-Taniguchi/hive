// Package extmcp exposes hive threads to outside agents as an MCP server
// (RMT-13). It handles one JSON-RPC 2.0 message at a time. The transport and
// the token lookup live elsewhere; every message is checked against the
// remote session that carried it.
package extmcp

import (
	"context"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/remote"
)

// Backend runs the thread operations. Results are encoded as JSON for the
// agent, and error messages are shown to it.
type Backend interface {
	ListThreads(ctx context.Context, project, state string) (any, error)
	ShowThread(ctx context.Context, threadID string) (any, error)
	ThreadStatus(ctx context.Context, threadID string) (any, error)
	StartThread(ctx context.Context, project, prompt, provider, model, mode string, worktree bool) (any, error)
	SendThread(ctx context.Context, threadID, prompt, provider, model string) (any, error)
	WaitThread(ctx context.Context, threadID string, timeoutSec int) (any, error)
	ConfigureThread(ctx context.Context, threadID, provider, model string) (any, error)
	PollEvents(ctx context.Context, cursor uint64, limit int) (any, error)
}

type Server struct {
	Backend    Backend
	ServerName string
	Version    string
}

// protocolVersion is the MCP revision this server answers initialize with.
const protocolVersion = "2024-11-05"

const (
	codeParse           = -32700
	codeInvalidRequest  = -32600
	codeMethodNotFound  = -32601
	codeInvalidParams   = -32602
	codeSessionInactive = -32001
	codeForbidden       = -32003
)

type object = map[string]any

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// HandleJSONRPC answers one message from sess. A notification gets no reply,
// even when the session has expired.
func (s Server) HandleJSONRPC(ctx context.Context, sess remote.Session, now time.Time, raw []byte) ([]byte, bool) {
	var q request
	var result any
	var failure *rpcError
	switch {
	// encoding/json repairs malformed UTF-8 inside strings, which would change a prompt.
	case !utf8.Valid(raw) || !json.Valid(raw):
		failure = &rpcError{codeParse, "Parse error"}
	case json.Unmarshal(raw, &q) != nil || q.JSONRPC != "2.0" || q.Method == "" || !validID(q.ID):
		q.ID = nil
		failure = &rpcError{codeInvalidRequest, "Invalid Request"}
	case q.ID == nil:
		return nil, false
	case !sess.Active(now):
		failure = &rpcError{codeSessionInactive, "Session expired or revoked"}
	default:
		result, failure = s.dispatch(ctx, sess, q)
	}
	reply := object{"jsonrpc": "2.0", "id": q.ID}
	if failure != nil {
		reply["error"] = failure
	} else {
		reply["result"] = result
	}
	// Backend values are already encoded inside the tool result text.
	out, _ := json.Marshal(reply)
	return out, true
}

func (s Server) dispatch(ctx context.Context, sess remote.Session, q request) (any, *rpcError) {
	switch q.Method {
	case "initialize":
		return object{
			"protocolVersion": protocolVersion,
			"capabilities":    object{"tools": object{}},
			"serverInfo":      object{"name": s.ServerName, "version": s.Version},
		}, nil
	case "ping":
		return object{}, nil
	case "tools/list":
		return object{"tools": visible(sess)}, nil
	case "tools/call":
		return s.call(ctx, sess, q.Params)
	}
	return nil, &rpcError{codeMethodNotFound, "Method not found"}
}

// validID accepts an absent ID (a notification), a string or an integer.
func validID(id json.RawMessage) bool {
	if len(id) == 0 || id[0] == '"' {
		return true
	}
	_, err := strconv.ParseInt(string(id), 10, 64)
	return err == nil
}

func toolResult(v any, err error) object {
	var text string
	if err == nil {
		var raw []byte
		raw, err = json.Marshal(v)
		text = string(raw)
	}
	if err != nil {
		text = err.Error()
	}
	return object{"content": []object{{"type": "text", "text": text}}, "isError": err != nil}
}
