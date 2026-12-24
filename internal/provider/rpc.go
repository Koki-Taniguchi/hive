package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

type packet struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code          int `json:"code"`
		Message, Data json.RawMessage
	} `json:"error"`
}

// The server can send a request while any outgoing RPC is pending. Replies
// preserve the wire ID (including numeric zero); item IDs are not RPC IDs.
type rpc struct {
	w         Wire
	versioned bool
	seq       int
	request   func(packet) (any, bool)
	notify    func(packet) error
}

func (c *rpc) send(v object) error {
	if c.versioned {
		v["jsonrpc"] = "2.0"
	}
	return c.w.Send(v)
}

func (c *rpc) read() (packet, error) {
	var p packet
	if err := c.w.Receive(&p); err != nil {
		return p, err
	}
	if p.Method == "" {
		return p, nil
	}
	if p.ID == nil {
		if c.notify != nil {
			return p, c.notify(p)
		}
		return p, nil
	}
	reply := object{"id": p.ID}
	var v any
	var ok bool
	if c.request != nil {
		v, ok = c.request(p)
	}
	if ok {
		reply["result"] = v
	} else {
		reply["error"] = object{"code": -32601, "message": "unsupported client request"}
	}
	return p, c.send(reply)
}

type rpcFailure struct {
	Method string
	Code   int
	Detail string // only when failedToStart, as other texts can repeat private input
	rate   bool
}

func (e rpcFailure) Error() string {
	text := fmt.Sprintf("%s rejected by provider (code %d)", e.Method, e.Code)
	if e.Detail != "" {
		text += ": " + e.Detail
	}
	return text
}

const maxFailureDetail = 400 // bytes

// failureDetail makes the message of an error a single short line. Failures
// are saved with the turn, so it leaves out anything like a credential.
func failureDetail(message, data json.RawMessage) string {
	var parts []string
	for _, raw := range []json.RawMessage{message, data} {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			text = string(raw)
		}
		text = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, strings.ToValidUTF8(text, ""))), " ")
		if text != "" && text != "null" && !slices.Contains(parts, text) {
			parts = append(parts, text)
		}
	}
	text := strings.Join(parts, " · ")
	if domain.ContainsSecret(string(message)) || domain.ContainsSecret(string(data)) || domain.ContainsSecret(text) {
		return "details hidden, they may contain a credential"
	}
	if len(text) > maxFailureDetail {
		text = strings.ToValidUTF8(text[:maxFailureDetail], "") + "…"
	}
	return text
}

// startMethods prepare a session, before the CLI has received any message.
var startMethods = []string{"initialize", "config/read", "collaborationMode/list", "thread/start", "session/new"}

// failedToStart reports an internal error of the CLI (JSON-RPC -32603) that a
// new process can get past without running anything twice.
func failedToStart(err error) bool {
	var failure rpcFailure
	return errors.As(err, &failure) && failure.Code == -32603 && !failure.rate && slices.Contains(startMethods, failure.Method)
}

func (c *rpc) call(method string, params any, result any) error {
	c.seq++
	id := fmt.Sprint(c.seq)
	if err := c.send(object{"id": c.seq, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		p, err := c.read()
		if err != nil {
			return err
		}
		if p.Method != "" {
			continue
		}
		if string(p.ID) != id {
			return errors.New("unexpected provider response ID")
		}
		if p.Error != nil {
			failure := rpcFailure{Method: method, Code: p.Error.Code, rate: p.Error.Code == 429 || http429(p.Error.Data) || http429(p.Error.Message)}
			if failedToStart(failure) {
				failure.Detail = failureDetail(p.Error.Message, p.Error.Data)
			}
			return failure
		}
		if result == nil {
			return nil
		}
		return decode(p.Result, result)
	}
}
