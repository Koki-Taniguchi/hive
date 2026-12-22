package remoteinfra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/extmcp"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/remote"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const maxRemoteBodyBytes = 1 << 20

type HealthInfo struct {
	OK          bool   `json:"ok"`
	Environment string `json:"environment"`
	Version     string `json:"version"`
	MCP         string `json:"mcp"`
}

type pairExchangeRequest struct {
	Code  string `json:"code"`
	Label string `json:"label,omitempty"`
}

type PairExchangeResponse struct {
	SessionID string             `json:"session_id"`
	Label     string             `json:"label"`
	Level     remote.AccessLevel `json:"level"`
	Token     string             `json:"token"`
}

type rpcResponse struct {
	Result host.Response `json:"result,omitzero"`
	Error  string        `json:"error,omitempty"`
}

// Event is one lifecycle notification for outside-agent polling/SSE (RMT-13).
type Event struct {
	Seq       uint64    `json:"seq"`
	Kind      string    `json:"kind"`
	ThreadID  string    `json:"thread_id,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// EventBus keeps a bounded ring of recent events and notifies SSE subscribers.
type EventBus struct {
	mu      sync.Mutex
	nextSeq uint64
	events  []Event
	subs    map[chan Event]struct{}
}

func (b *EventBus) Publish(kind, threadID, summary string, now time.Time) Event {
	b.mu.Lock()
	b.nextSeq++
	ev := Event{Seq: b.nextSeq, Kind: kind, ThreadID: threadID, Summary: summary, Timestamp: now}
	b.events = append(b.events, ev)
	if len(b.events) > 256 {
		b.events = b.events[len(b.events)-256:]
	}
	subs := make([]chan Event, 0, len(b.subs))
	for ch := range b.subs {
		subs = append(subs, ch)
	}
	b.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
		}
	}
	return ev
}

func (b *EventBus) Poll(cursor uint64, limit int) ([]Event, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var out []Event
	for _, ev := range b.events {
		if ev.Seq > cursor {
			out = append(out, ev)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, b.nextSeq
}

func (b *EventBus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	b.mu.Lock()
	if b.subs == nil {
		b.subs = make(map[chan Event]struct{})
	}
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

// HostBackend bridges extmcp.Backend to a local host.Executor (RMT-13).
type HostBackend struct {
	Host   host.Executor
	Events *EventBus
	Now    func() time.Time
}

func (b HostBackend) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now().UTC()
}

func (b HostBackend) ListThreads(ctx context.Context, project, state string) (any, error) {
	res, err := b.Host.Call(ctx, host.Request{
		Op:    host.List,
		Query: catalog.Query{Project: project, State: state},
	}, host.Events{})
	if err != nil {
		return nil, err
	}
	return map[string]any{"threads": res.Threads}, nil
}

func (b HostBackend) ShowThread(ctx context.Context, threadID string) (any, error) {
	res, err := b.Host.Call(ctx, host.Request{Op: host.Show, Thread: threadID}, host.Events{})
	if err != nil {
		return nil, err
	}
	return withoutVerbatim(res).Timeline, nil
}

// withoutVerbatim drops full commands and reasoning from every turn in a
// response. They can hold secrets, and a paired client may be read-only. They
// would also push long threads past the client's response size limit.
func withoutVerbatim(r host.Response) host.Response {
	if r.Timeline != nil {
		tl := *r.Timeline
		tl.Turns = slices.Clone(tl.Turns)
		for i := range tl.Turns {
			reply := &tl.Turns[i].Reply
			reply.Activity = reply.Activity.WithoutVerbatim()
		}
		r.Timeline = &tl
	}
	if r.Outcome != nil {
		out := *r.Outcome
		out.Turn.Reply.Activity = out.Turn.Reply.Activity.WithoutVerbatim()
		r.Outcome = &out
	}
	if r.Pending != nil {
		turn := *r.Pending
		turn.Reply.Activity = turn.Reply.Activity.WithoutVerbatim()
		r.Pending = &turn
	}
	return r
}

func (b HostBackend) ThreadStatus(ctx context.Context, threadID string) (any, error) {
	res, err := b.Host.Call(ctx, host.Request{Op: host.Status, Thread: threadID}, host.Events{})
	if err != nil {
		return nil, err
	}
	return res.Status, nil
}

func (b HostBackend) StartThread(ctx context.Context, project, prompt, provider, model, mode string, worktree bool) (any, error) {
	perm, plan := mapMCPMode(mode)
	key := randomID("ext")
	res, err := b.Host.Call(ctx, host.Request{
		Op: host.Send,
		Submit: usecase.Submit{
			Key:        key,
			Project:    project,
			Provider:   provider,
			Model:      model,
			Permission: perm,
			Plan:       plan,
			Worktree:   worktree,
			Text:       prompt,
		},
	}, host.Events{})
	if err != nil {
		return nil, err
	}
	threadID := key
	reply := ""
	if res.Outcome != nil {
		if res.Outcome.Turn.At.Thread != "" {
			threadID = res.Outcome.Turn.At.Thread
		}
		reply = res.Outcome.Turn.Reply.Text
	}
	if b.Events != nil {
		b.Events.Publish("thread_started", threadID, "Started via external MCP", b.now())
	}
	return map[string]any{"thread_id": threadID, "reply": reply}, nil
}

func (b HostBackend) SendThread(ctx context.Context, threadID, prompt, provider, model string) (any, error) {
	key := randomID("ext")
	res, err := b.Host.Call(ctx, host.Request{
		Op: host.Send,
		Submit: usecase.Submit{
			Key:      key,
			Thread:   threadID,
			Provider: provider,
			Model:    model,
			Text:     prompt,
		},
	}, host.Events{})
	if err != nil {
		return nil, err
	}
	reply := ""
	if res.Outcome != nil {
		reply = res.Outcome.Turn.Reply.Text
	}
	if b.Events != nil {
		b.Events.Publish("turn_completed", threadID, "Completed via external MCP", b.now())
	}
	return map[string]any{"thread_id": threadID, "reply": reply}, nil
}

func (b HostBackend) WaitThread(ctx context.Context, threadID string, timeoutSec int) (any, error) {
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	if timeoutSec > 300 {
		timeoutSec = 300
	}
	deadline := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		res, err := b.Host.Call(ctx, host.Request{Op: host.Status, Thread: threadID}, host.Events{})
		if err != nil {
			return nil, err
		}
		if res.Status == nil || (res.Status.Thread.Active == "" && res.Status.Waiting == 0) {
			return map[string]any{"thread_id": threadID, "settled": true, "status": res.Status}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return map[string]any{"thread_id": threadID, "settled": false, "status": res.Status}, nil
		case <-ticker.C:
		}
	}
}

func (b HostBackend) ConfigureThread(ctx context.Context, threadID, provider, model string) (any, error) {
	_, err := b.Host.Call(ctx, host.Request{
		Op:       host.Configure,
		Thread:   threadID,
		Provider: provider,
		Model:    model,
	}, host.Events{})
	if err != nil {
		return nil, err
	}
	if b.Events != nil {
		b.Events.Publish("thread_configured", threadID, provider+"/"+model, b.now())
	}
	return map[string]any{"thread_id": threadID, "configured": true}, nil
}

func (b HostBackend) PollEvents(_ context.Context, cursor uint64, limit int) (any, error) {
	if b.Events == nil {
		return map[string]any{"events": []Event{}, "cursor": cursor}, nil
	}
	evs, latest := b.Events.Poll(cursor, limit)
	return map[string]any{"events": slices.Clone(evs), "cursor": latest}, nil
}

func mapMCPMode(raw string) (policy.Permission, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "plan":
		return "", true
	case "accept-edits", "acceptedits":
		return policy.AcceptEdits, false
	case "workspace-write":
		return policy.WorkspaceWrite, false
	case "auto":
		return policy.Auto, false
	case "full-access", "bypasspermissions":
		return policy.Bypass, false
	case "default":
		return policy.Default, false
	default:
		return "", false
	}
}

// Server serves authenticated Remote RPC (/api/v1/*) and External-Agent MCP
// (/mcp, /mcp/events) over HTTP (RMT-01, RMT-03, RMT-11, RMT-13).
type Server struct {
	Store   Store
	Host    host.Executor
	Events  *EventBus
	Version string
	Now     func() time.Time
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s *Server) events() *EventBus {
	if s.Events == nil {
		s.Events = &EventBus{}
	}
	return s.Events
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("POST /api/v1/pair/exchange", s.handlePairExchange)
	mux.HandleFunc("POST /api/v1/rpc", s.handleRPC)
	mux.HandleFunc("POST /mcp", s.handleMCP)
	mux.HandleFunc("GET /mcp/events", s.handleMCPEvents)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	envName, _ := s.Store.EnvironmentName()
	ver := s.Version
	if ver == "" {
		ver = "0.1.0-dev"
	}
	writeJSON(w, http.StatusOK, HealthInfo{
		OK:          true,
		Environment: envName,
		Version:     ver,
		MCP:         "/mcp",
	})
}

func (s *Server) handlePairExchange(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	var req pairExchangeRequest
	if err := json.Unmarshal(body, &req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pairing code is required"})
		return
	}
	sess, rawToken, err := s.Store.ExchangePairing(r.Context(), strings.TrimSpace(req.Code), req.Label, s.now())
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, PairExchangeResponse{
		SessionID: sess.ID,
		Label:     sess.Label,
		Level:     sess.Level,
		Token:     rawToken,
	})
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if s.Host == nil {
		writeJSON(w, http.StatusServiceUnavailable, rpcResponse{Error: "host unavailable"})
		return
	}
	rawToken := bearerToken(r.Header.Get("Authorization"))
	if rawToken == "" {
		writeJSON(w, http.StatusUnauthorized, rpcResponse{Error: "missing bearer token"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRemoteBodyBytes))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, rpcResponse{Error: "request too large"})
		return
	}
	var q host.Request
	if err := json.Unmarshal(body, &q); err != nil || q.Op == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{Error: "invalid host request"})
		return
	}
	required, ok := remote.ScopeForHostOp(string(q.Op))
	if !ok {
		writeJSON(w, http.StatusForbidden, rpcResponse{Error: "unsupported remote operation"})
		return
	}
	sess, err := s.Store.VerifyToken(r.Context(), rawToken, required, s.now())
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, remote.ErrScopeDenied) {
			status = http.StatusForbidden
		}
		writeJSON(w, status, rpcResponse{Error: err.Error()})
		return
	}
	// Enforce permission ceiling on mutating turns (RMT-08).
	if q.Op == host.Send || q.Op == host.Enqueue || q.Op == host.Steer || q.Op == host.Compare {
		capped, capErr := remote.CapPermission(sess.Level, q.Submit.Permission)
		if capErr != nil {
			writeJSON(w, http.StatusForbidden, rpcResponse{Error: capErr.Error()})
			return
		}
		q.Submit.Permission = capped
	}
	res, err := s.Host.Call(r.Context(), q, host.Events{})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{Error: err.Error()})
		return
	}
	if q.Op == host.Send || q.Op == host.Enqueue {
		s.events().Publish("rpc_"+string(q.Op), q.Submit.ThreadID(), "Executed via remote RPC", s.now())
	}
	writeJSON(w, http.StatusOK, rpcResponse{Result: withoutVerbatim(res)})
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s.Host == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "host unavailable"})
		return
	}
	rawToken := bearerToken(r.Header.Get("Authorization"))
	if rawToken == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing bearer token"})
		return
	}
	sess, err := s.Store.VerifyToken(r.Context(), rawToken, remote.ScopeRead, s.now())
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, remote.ErrScopeDenied) {
			status = http.StatusForbidden
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRemoteBodyBytes))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large"})
		return
	}
	ver := s.Version
	if ver == "" {
		ver = "0.1.0-dev"
	}
	mcpSrv := extmcp.Server{
		Backend:    HostBackend{Host: s.Host, Events: s.events(), Now: s.Now},
		ServerName: "hive",
		Version:    ver,
	}
	reply, hasReply := mcpSrv.HandleJSONRPC(r.Context(), sess, s.now(), raw)
	if !hasReply {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(reply)
	_, _ = w.Write([]byte("\n"))
}

func (s *Server) handleMCPEvents(w http.ResponseWriter, r *http.Request) {
	rawToken := bearerToken(r.Header.Get("Authorization"))
	if rawToken == "" {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	if _, err := s.Store.VerifyToken(r.Context(), rawToken, remote.ScopeRead, s.now()); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch, unsub := s.events().Subscribe()
	defer unsub()
	fmt.Fprintf(w, "event: ready\ndata: {\"ok\":true}\n\n")
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Kind, data)
			flusher.Flush()
		}
	}
}

func bearerToken(authHeader string) string {
	const prefix = "Bearer "
	if len(authHeader) > len(prefix) && strings.EqualFold(authHeader[:len(prefix)], prefix) {
		return strings.TrimSpace(authHeader[len(prefix):])
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
