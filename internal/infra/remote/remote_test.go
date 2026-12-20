package remoteinfra

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/remote"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type fakeHost struct {
	lastReq host.Request
	threads []domain.Thread
}

func (f *fakeHost) Call(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
	f.lastReq = q
	switch q.Op {
	case host.List:
		return host.Response{Threads: f.threads}, nil
	case host.Status:
		return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: q.Thread}}}, nil
	case host.Send:
		return host.Response{
			Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					At:    policy.Anchor{Thread: q.Submit.ThreadID()},
					Reply: agent.Result{Text: "remote ok"},
				},
			},
		}, nil
	default:
		return host.Response{}, nil
	}
}

type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestRemotePairingRPCAndExternalMCP(t *testing.T) {
	home := t.TempDir()
	store := NewStore(home)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	if err := store.SetEnvironmentName(ctx, "workstation"); err != nil {
		t.Fatal(err)
	}
	_, rawCode, err := store.CreatePairing(ctx, "laptop", remote.LevelStandard, []remote.Scope{remote.ScopeRead, remote.ScopeWrite}, 10*time.Minute, now)
	if err != nil {
		t.Fatalf("CreatePairing: %v", err)
	}

	fh := &fakeHost{threads: []domain.Thread{{ID: "thr-1", Title: "Demo"}}}
	srv := &Server{
		Store:   store,
		Host:    fh,
		Version: "0.1.0-dev",
		Now:     func() time.Time { return now },
	}
	handler := srv.Handler()
	inMemHTTP := &http.Client{Transport: handlerTransport{h: handler}}

	// 1. Pair exchange over HTTP client (one-time code -> bearer token).
	client := &HTTPClient{BaseURL: "http://hive.local", HTTPClient: inMemHTTP, Now: func() time.Time { return now }}
	health, err := client.Health(ctx)
	if err != nil || !health.OK || health.Environment != "workstation" {
		t.Fatalf("Health unexpected: %+v err=%v", health, err)
	}
	exch, err := client.ExchangePairing(ctx, rawCode, "my-laptop")
	if err != nil || exch.Token == "" {
		t.Fatalf("ExchangePairing: %+v err=%v", exch, err)
	}
	// Second exchange with same code must fail (one-time).
	if _, err := client.ExchangePairing(ctx, rawCode, "replay"); err == nil {
		t.Fatal("expected replay of pairing code to fail")
	}

	// 2. Authenticated RPC: List succeeds, Send with Bypass is capped down to Auto for standard session!
	client.Token = exch.Token
	listRes, err := client.Call(ctx, host.Request{Op: host.List}, host.Events{})
	if err != nil || len(listRes.Threads) != 1 {
		t.Fatalf("remote List: %+v err=%v", listRes, err)
	}
	sendRes, err := client.Call(ctx, host.Request{
		Op: host.Send,
		Submit: usecase.Submit{
			Key:        "k1",
			Project:    "/work/hive",
			Permission: policy.Bypass,
			Text:       "hello remote",
		},
	}, host.Events{})
	if err != nil || sendRes.Outcome == nil || sendRes.Outcome.Turn.Reply.Text != "remote ok" {
		t.Fatalf("remote Send: %+v err=%v", sendRes, err)
	}
	if fh.lastReq.Submit.Permission != policy.Auto {
		t.Fatalf("expected standard session to cap Bypass to Auto, got %q", fh.lastReq.Submit.Permission)
	}

	// 3. Read-only link rejects Send and allows List (RMT-09).
	roSess, roToken, err := store.CreateSession(ctx, "viewer", remote.LevelReadOnly, nil, now)
	if err != nil || roSess.ID == "" {
		t.Fatalf("CreateSession ro: %v", err)
	}
	link, err := store.AddLink(ctx, "prod", "http://hive.local", roToken, remote.LevelReadOnly, now)
	if err != nil {
		t.Fatalf("AddLink: %v", err)
	}
	roClient := &HTTPClient{BaseURL: link.TargetURL, Token: roToken, Link: &link, HTTPClient: inMemHTTP, Now: func() time.Time { return now }}
	if _, err := roClient.Call(ctx, host.Request{Op: host.List}, host.Events{}); err != nil {
		t.Fatalf("read-only link List failed: %v", err)
	}
	if _, err := roClient.Call(ctx, host.Request{Op: host.Send, Submit: usecase.Submit{Key: "k2", Text: "no"}}, host.Events{}); err == nil {
		t.Fatal("expected read-only link Send to fail")
	}

	// 4. External-agent MCP over POST /mcp (RMT-13): tools/list + hive_thread_list + hive_events_poll!
	mcpCall := func(token, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		raw, _ := io.ReadAll(rec.Result().Body)
		return rec.Code, string(raw)
	}
	code, resp := mcpCall(roToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if code != http.StatusOK || !strings.Contains(resp, "hive_thread_list") || strings.Contains(resp, "hive_thread_start") {
		t.Fatalf("read-only MCP tools/list unexpected (%d): %s", code, resp)
	}
	code, resp = mcpCall(exch.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hive_thread_list","arguments":{}}}`)
	if code != http.StatusOK || !strings.Contains(resp, "thr-1") {
		t.Fatalf("MCP hive_thread_list unexpected (%d): %s", code, resp)
	}
	code, resp = mcpCall(exch.Token, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hive_events_poll","arguments":{"cursor":0}}}`)
	if code != http.StatusOK || !strings.Contains(resp, "rpc_send") {
		t.Fatalf("MCP hive_events_poll unexpected (%d): %s", code, resp)
	}

	// 5. Multi-route probing picks healthy route (RMT-04).
	multi := &HTTPClient{
		Routes: []remote.Route{
			{Kind: remote.RouteLAN, Address: "http://hive.local"},
		},
		HTTPClient: inMemHTTP,
		Now:        func() time.Time { return now },
	}
	probed := multi.ProbeRoutes(ctx)
	if len(probed) != 1 || !probed[0].Healthy {
		t.Fatalf("expected healthy probed route: %+v", probed)
	}
	var dummy json.RawMessage
	_ = dummy
}
