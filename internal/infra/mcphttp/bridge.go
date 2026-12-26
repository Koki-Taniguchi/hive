package mcphttp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

type bridge struct {
	endpoint Endpoint
	dst      io.Writer
	writeMu  sync.Mutex
	mu       sync.Mutex
	active   map[string]context.CancelFunc
}

func (m envelope) request() bool { return m.Method != "" && m.ID != nil }
func key(id json.RawMessage) string {
	if len(id) > 0 && id[0] == '"' {
		var decoded string
		_ = json.Unmarshal(id, &decoded)
		return strconv.Quote(decoded)
	}
	return string(id)
}

var errOutput = errors.New("MCP client disconnected")

func (b *bridge) write(frame []byte) error {
	var buf bytes.Buffer
	if json.Compact(&buf, frame) != nil {
		return ErrProtocol
	}
	buf.WriteByte('\n')
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	n, err := b.dst.Write(buf.Bytes())
	if err != nil || n != buf.Len() {
		return errOutput
	}
	return nil
}

func (b *bridge) invoke(ctx context.Context, s session, q envelope, data []byte) (session, error) {
	one, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	next, err := b.exchange(one, s, q, data)
	if err == nil || !q.request() || errors.Is(err, errOutput) || ctx.Err() != nil {
		return next, err
	}
	// A rejected discovery probe lets a dual-era stdio client fall back
	// to initialize. Never replay a tools/call after an ambiguous failure.
	code, message := -32000, "MCP request failed"
	switch {
	case errors.Is(err, ErrAuth):
		message = "MCP authorization required"
	case q.Method == "server/discover":
		code, message = -32601, "Method not found"
	}
	failure, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": code, "message": message}})
	return s, b.write(failure)
}

func (b *bridge) interrupt(id json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if stop := b.active[key(id)]; stop != nil {
		stop()
	}
}

func (b *bridge) launch(ctx context.Context, jobs *sync.WaitGroup, stop context.CancelCauseFunc, s session, q envelope, data []byte) error {
	k := key(q.ID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[k] != nil || len(b.active) >= 16 {
		return ErrProtocol
	}
	call, cancel := context.WithCancel(ctx)
	b.active[k] = cancel
	copyData := bytes.Clone(data)
	jobs.Go(func() {
		defer cancel()
		_, err := b.invoke(call, s, q, copyData)
		b.mu.Lock()
		delete(b.active, k)
		b.mu.Unlock()
		if err != nil && call.Err() == nil {
			stop(err)
		}
	})
	return nil
}

// Serve owns one connection. Handshake and one-way messages preserve input
// order. Requests can overlap so cancellation and server RPCs remain usable.
func (e Endpoint) Serve(parent context.Context, in io.ReadCloser, out io.WriteCloser) (err error) {
	if !mcpconfig.ValidURL(e.URL) {
		return ErrProtocol
	}
	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)
	b := bridge{endpoint: e, dst: CancelWriter(ctx, out), active: map[string]context.CancelFunc{}}
	closeOnStop := context.AfterFunc(ctx, func() { in.Close(); out.Close() })
	defer closeOnStop()
	var jobs sync.WaitGroup
	var state session
	defer func() {
		if err != nil {
			stop(err)
		}
		jobs.Wait()
		e.close(ctx, state)
		if reason := context.Cause(ctx); reason != nil {
			err = reason
		}
	}()
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 4096), limit)
	for scan.Scan() {
		q, err := parse(scan.Bytes())
		if err != nil {
			return err
		}
		if q.Method == "notifications/cancelled" && q.ID == nil {
			b.interrupt(q.Params.RequestID)
			if state.version == "" {
				continue
			}
		}
		switch {
		case q.Method == "initialize" || q.Method == "server/discover":
			if !q.request() || state.version != "" {
				return ErrProtocol
			}
			state, err = b.invoke(ctx, state, q, scan.Bytes())
		case state.version == "" && q.Params.Meta.Version == "":
			return ErrProtocol
		case !q.request():
			_, err = b.invoke(ctx, state, q, scan.Bytes())
		default:
			err = b.launch(ctx, &jobs, stop, state, q, scan.Bytes())
		}
		if err != nil {
			return err
		}
	}
	if scan.Err() != nil {
		return ErrProtocol
	}
	return nil
}
