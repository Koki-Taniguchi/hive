package provider

import (
	"encoding/json"
	"errors"
	"fmt"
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
	rate   bool
}

func (e rpcFailure) Error() string {
	return fmt.Sprintf("%s rejected by provider (code %d)", e.Method, e.Code)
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
			return rpcFailure{Method: method, Code: p.Error.Code, rate: p.Error.Code == 429 || http429(p.Error.Data) || http429(p.Error.Message)}
		}
		if result == nil {
			return nil
		}
		return decode(p.Result, result)
	}
}
