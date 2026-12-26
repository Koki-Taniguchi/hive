// Package mcp handles JSON-RPC over a single pair of stdio streams. Authority
// comes from a bound grant, never request metadata sent by the model.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type Backend interface {
	ToolAccess(context.Context, agent.Grant) (policy.Tools, error)
	CallTool(context.Context, agent.Grant, string, agent.ToolInput) (any, error)
}

type Server struct {
	API   Backend
	Grant agent.Grant
}

type object = map[string]any

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (s Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	in := bufio.NewScanner(r)
	in.Buffer(nil, 1<<20)
	out := json.NewEncoder(w)
	var initialized, ready bool
	for in.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var q request
		// Only JSON whitespace is allowed. encoding/json repairs malformed
		// UTF-8 inside strings, which would change a tool argument.
		data := in.Bytes()
		var result any
		var failure object
		reject := func(code int, msg string) { failure = object{"code": code, "message": msg} }
		switch {
		case !utf8.Valid(data) || !json.Valid(data):
			reject(-32700, "Parse error")
		case json.Unmarshal(data, &q) != nil || q.JSONRPC != "2.0" || q.Method == "" || !validID(q.ID):
			q.ID = nil
			reject(-32600, "Invalid Request")
		case q.ID == nil:
			if initialized && q.Method == "notifications/initialized" {
				ready = true
			}
			continue
		case q.Method == "initialize" && !initialized:
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if json.Unmarshal(q.Params, &params) != nil || params.ProtocolVersion == "" {
				reject(-32602, "Missing protocolVersion")
				break
			}
			version := params.ProtocolVersion
			switch version {
			case "2024-11-05", "2025-03-26", "2025-06-18":
			default:
				version = "2025-11-25"
			}
			result = object{"protocolVersion": version, "capabilities": object{"tools": object{}}, "serverInfo": object{"name": "hive", "version": "0.1.0"}}
			initialized = true
		case q.Method == "ping":
			result = object{}
		case !ready:
			reject(-32002, "Not initialized")
		case q.Method == "tools/list" || q.Method == "tools/call":
			access, err := s.API.ToolAccess(ctx, s.Grant)
			if err != nil || !access.Enabled {
				reject(-32001, "Turn unavailable")
				break
			}
			tools := available(access)
			if q.Method == "tools/list" {
				result = object{"tools": tools}
				break
			}
			name, input, ok := parseCall(q.Params, tools)
			if !ok {
				reject(-32602, "Invalid tool or arguments")
				break
			}
			value, err := s.API.CallTool(ctx, s.Grant, name, input)
			result = toolResult(value, err)
		default:
			reject(-32601, "Method not found")
		}
		reply := object{"jsonrpc": "2.0", "id": q.ID}
		if failure != nil {
			reply["error"] = failure
		} else {
			reply["result"] = result
		}
		if err := out.Encode(reply); err != nil {
			return err
		}
	}
	return in.Err()
}

func validID(id json.RawMessage) bool {
	if len(id) == 0 || id[0] == '"' {
		return true
	}
	_, err := strconv.ParseInt(string(id), 10, 64)
	return err == nil
}

func toolResult(v any, err error) object {
	raw, marshalErr := json.Marshal(v)
	text := string(raw)
	if plain, ok := v.(agent.PlainText); ok {
		text = string(plain)
	}
	failed := err != nil || marshalErr != nil
	if failed {
		var full domain.MemoryFullError
		refusal, refused := errors.AsType[agent.Refusal](err)
		switch {
		case refused:
			text = "Refused: " + string(refusal) + "."
		case errors.Is(err, domain.ErrMemoryChanged):
			text = "Revision changed. Read the current notes and reconcile before writing."
		case errors.Is(err, domain.ErrNoteMissing):
			text = "Note not found."
		case errors.Is(err, domain.ErrProtectedNote):
			text = "Cannot overwrite or remove user-authored or imported notes; only agent or auto-saved notes can be modified or replaced."
		case errors.As(err, &full):
			text = fmt.Sprintf("Memory scope full (%d/%d bytes, %d/%d notes). Shorten this note, or merge related agent or auto-saved notes via \"replaces\".", full.Bytes, full.ByteLimit, full.Notes, full.NoteLimit)
		case errors.Is(err, domain.ErrMemoryFull):
			text = "Memory scope full. Shorten this note, or merge related agent or auto-saved notes via \"replaces\"."
		case errors.Is(err, domain.ErrSensitiveNote):
			text = "Rejected: note appears to contain a secret or credential. Remove sensitive values before saving."
		case errors.Is(err, domain.ErrInvalidNoteName):
			text = "Invalid note name. Use 1 to 128 UTF-8 bytes without control characters."
		case errors.Is(err, domain.ErrInvalidNoteBody):
			text = "Empty or invalid note text. Provide non-blank UTF-8 text."
		default:
			text = "Operation unavailable or invalid. Check the current scope, data limits and turn status."
		}
	}
	return object{"content": []object{{"type": "text", "text": text}}, "isError": failed}
}
