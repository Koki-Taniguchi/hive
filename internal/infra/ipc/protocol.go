// Package ipc transfers a single authenticated command per connection.
// Losing the connection never resubmits or interrupts an admitted turn.
package ipc

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/host"
)

const (
	version         = 1
	ioTimeout       = 5 * time.Second
	approvalTimeout = 2 * time.Minute
	maxRequest      = 1 << 20
)

type command struct {
	Version int          `json:"version"`
	Token   string       `json:"token"`
	Request host.Request `json:"request"`
}
type frame struct {
	Started *domain.Effect  `json:"started,omitempty"`
	Text    string          `json:"text,omitempty"`
	Ask     *agent.Approval `json:"ask,omitempty"`
	Nonce   string          `json:"nonce,omitempty"`
	Result  *host.Response  `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
}
type answer struct {
	Nonce string `json:"nonce"`
	Allow bool   `json:"allow"`
}

func secret() string {
	var token [32]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

func (s *Server) handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	scanner := bufio.NewScanner(c)
	scanner.Buffer(make([]byte, 4096), maxRequest)
	enc := json.NewEncoder(c)
	connected := true
	send := func(m frame) bool {
		if connected {
			c.SetWriteDeadline(time.Now().Add(ioTimeout))
			if enc.Encode(m) != nil {
				connected = false
				c.Close()
			}
		}
		return connected
	}
	c.SetReadDeadline(time.Now().Add(ioTimeout))
	var cmd command
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &cmd) != nil ||
		cmd.Version != version || len(s.token) == 0 || subtle.ConstantTimeCompare([]byte(cmd.Token), []byte(s.token)) != 1 {
		send(frame{Error: "authentication or protocol version rejected"})
		return
	}
	c.SetReadDeadline(time.Time{})
	detach := cmd.Request.Detach
	cmd.Request.Detach = false
	events := host.Events{
		Started: func(id, key string) {
			send(frame{Started: &domain.Effect{Thread: id, Key: key}})
			if detach {
				connected = false
				c.Close()
			}
		},
		Text: func(text string) {
			if text != "" {
				send(frame{Text: text})
			}
		},
		Confirm: func(run context.Context, a agent.Approval) bool {
			if !connected || detach || run.Err() != nil {
				return false
			}
			nonce := secret()
			if !send(frame{Ask: &a, Nonce: nonce}) {
				return false
			}
			c.SetReadDeadline(time.Now().Add(approvalTimeout))
			wake := context.AfterFunc(run, func() { c.SetReadDeadline(time.Now()) })
			defer wake()
			var reply answer
			if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &reply) != nil || reply.Nonce != nonce {
				connected = false
				c.Close()
				return false
			}
			return run.Err() == nil && reply.Allow
		},
	}
	// Cancellation belongs to the server or an explicit stop, never to EOF.
	result, err := s.api.Call(ctx, cmd.Request, events)
	if err != nil {
		send(frame{Error: err.Error()})
		return
	}
	send(frame{Result: &result})
}

// One connection per Call allows any number of independent simultaneous turns.
type Remote struct {
	token string
	dial  func(context.Context) (net.Conn, error)
}

func (r Remote) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	c, err := r.dial(ctx)
	if err != nil {
		return host.Response{}, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	enc, input := json.NewEncoder(c), bufio.NewReader(c)
	c.SetWriteDeadline(time.Now().Add(ioTimeout))
	if err := enc.Encode(command{Version: version, Token: r.token, Request: q}); err != nil {
		return host.Response{}, err
	}
	var started *domain.Effect
	for {
		var m frame
		// Consume the entire line before sending a reply. Stopping at the
		// closing brace can leave an unbuffered writer blocked on the LF.
		line, err := input.ReadBytes('\n')
		if err == nil {
			err = json.Unmarshal(line, &m)
		}
		if err != nil {
			if ctx.Err() != nil {
				return host.Response{}, ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return host.Response{}, fmt.Errorf("server connection lost, inspect thread before retrying: %w", err)
		}
		switch {
		case m.Error != "":
			return host.Response{}, errors.New(m.Error)
		case m.Started != nil:
			started = m.Started
			if h.Started != nil {
				h.Started(started.Thread, started.Key)
			}
			if q.Detach {
				return host.Response{Accepted: started}, nil
			}
		case m.Text != "":
			if h.Text != nil {
				h.Text(m.Text)
			}
		case m.Ask != nil:
			ok := started != nil && m.Nonce != "" && m.Ask.Run == started.Key && h.Confirm != nil && h.Confirm(ctx, *m.Ask)
			c.SetWriteDeadline(time.Now().Add(ioTimeout))
			if err := enc.Encode(answer{Nonce: m.Nonce, Allow: ok}); err != nil {
				return host.Response{}, err
			}
		case m.Result != nil:
			return *m.Result, nil
		default:
			return host.Response{}, errors.New("invalid server frame")
		}
	}
}
