// Package mcphttp translates line-framed MCP into Streamable HTTP. A
// connection owns its own session, outstanding requests and cancellation.
package mcphttp

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const limit = 8 << 20

var (
	ErrProtocol = errors.New("invalid MCP transport message")
	ErrRemote   = errors.New("MCP service unavailable")
	ErrAuth     = errors.New("MCP authorization required")
)

type envelope struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Name      string          `json:"name"`
		URI       string          `json:"uri"`
		RequestID json.RawMessage `json:"requestId"`
		Meta      struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func parse(data []byte) (envelope, error) {
	var msg envelope
	if len(data) > limit || !utf8.Valid(data) || json.Unmarshal(data, &msg) != nil || msg.Version != "2.0" || len(msg.ID) > 1024 {
		return msg, ErrProtocol
	}
	if msg.ID != nil && msg.ID[0] != '"' {
		if _, err := strconv.ParseInt(string(msg.ID), 10, 64); err != nil {
			return msg, ErrProtocol
		}
	}
	if msg.Method == "" {
		if msg.ID == nil || (msg.Result == nil) == (msg.Error == nil) {
			return msg, ErrProtocol
		}
	} else if !visible(msg.Method) || msg.Result != nil || msg.Error != nil {
		return msg, ErrProtocol
	}
	return msg, nil
}

func visible(v string) bool {
	if len(v) == 0 || len(v) > 1024 {
		return false
	}
	for _, c := range v {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

func mirroredName(v string) string {
	if strings.TrimSpace(v) != v || strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?=") || strings.IndexFunc(v, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
	}
	return v
}

func (q envelope) headers(h http.Header) error {
	version := q.Params.Meta.Version
	if version == "" {
		return nil
	}
	if !visible(version) || !visible(q.Method) {
		return ErrProtocol
	}
	h.Set("MCP-Protocol-Version", version)
	h.Set("Mcp-Method", q.Method)
	var name string
	switch q.Method {
	case "tools/call", "prompts/get":
		name = q.Params.Name
	case "resources/read":
		name = q.Params.URI
	default:
		return nil
	}
	if name == "" || len(name) > 4096 {
		return ErrProtocol
	}
	h.Set("Mcp-Name", mirroredName(name))
	return nil
}

// A data event may span lines. Only the response matching the caller's ID
// ends this POST, even when the HTTP server leaves the event stream open.
func events(r io.Reader, dispatch func([]byte) (bool, error)) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), limit)
	var frame bytes.Buffer
	for s.Scan() {
		line := s.Bytes()
		if len(line) == 0 {
			if frame.Len() > 0 {
				done, err := dispatch(frame.Bytes())
				if err != nil || done {
					return err
				}
				frame.Reset()
			}
			continue
		}
		value, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		value = bytes.TrimPrefix(value, []byte(" "))
		if frame.Len()+len(value)+1 > limit {
			return ErrProtocol
		}
		if frame.Len() > 0 {
			frame.WriteByte('\n')
		}
		frame.Write(value)
	}
	return ErrProtocol
}
