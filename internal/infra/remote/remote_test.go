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

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/remote"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type fakeHost struct {
	lastReq  host.Request
	threads  []domain.Thread
	timeline *usecase.Timeline
}

func (f *fakeHost) Call(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
	f.lastReq = q
	switch q.Op {
	case host.List:
		return host.Response{Threads: f.threads}, nil
	case host.Show:
		return host.Response{Timeline: f.timeline}, nil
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

func TestHostBackendShowThreadStripsScriptsThoughtsAndClipped(t *testing.T) {
	shared := &usecase.Timeline{
		Thread: domain.Thread{ID: "thr-1", Title: "Demo"},
		Turns: []domain.Turn{
			{
				Key: "turn-1",
				Reply: agent.Result{
					Text: "done",
					Activity: activity.Log{
						Items:    []activity.Item{{Number: 1, Kind: activity.Command, State: activity.Completed, ExitCode: new(0)}},
						Headings: map[int]activity.Heading{1: {Tool: "Bash", Subject: "git diff"}},
						Scripts:  map[int]string{1: "git diff -- secret.txt"},
						Thoughts: []activity.Thought{{After: 0, Text: "private reasoning"}},
						Clipped:  true,
					},
				},
			},
		},
	}
	backend := HostBackend{Host: &fakeHost{timeline: shared}}
	got, err := backend.ShowThread(context.Background(), "thr-1")
	if err != nil {
		t.Fatal(err)
	}
	tl, ok := got.(*usecase.Timeline)
	if !ok || tl == nil || len(tl.Turns) != 1 {
		t.Fatalf("unexpected timeline: %#v", got)
	}
	act := tl.Turns[0].Reply.Activity
	if act.Scripts != nil || act.Thoughts != nil || act.Clipped {
		t.Fatalf("expected Scripts/Thoughts/Clipped stripped, got %#v", act)
	}
	if len(act.Items) != 1 || act.Headings[1] != (activity.Heading{Tool: "Bash", Subject: "git diff"}) {
		t.Fatalf("expected Items and Headings preserved, got %#v", act)
	}
	// Shared timeline returned by the host must not be mutated.
	orig := shared.Turns[0].Reply.Activity
	if orig.Scripts[1] != "git diff -- secret.txt" || len(orig.Thoughts) != 1 || !orig.Clipped {
		t.Fatalf("shared timeline was mutated: %#v", orig)
	}
	// Nil timeline passes through safely.
	nilBackend := HostBackend{Host: &fakeHost{timeline: nil}}
	nilGot, err := nilBackend.ShowThread(context.Background(), "thr-nil")
	if err != nil || nilGot != (*usecase.Timeline)(nil) {
		t.Fatalf("nil timeline: got=%#v err=%v", nilGot, err)
	}
}

func TestRemoteRPCNeverReturnsScriptsOrReasoning(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	turn := domain.Turn{Key: "k", ShellContext: "verbatim-output", Reply: agent.Result{Text: "answer", Activity: activity.Log{
		Items:    []activity.Item{{Number: 1, Kind: activity.Command, State: activity.Completed}},
		Headings: map[int]activity.Heading{1: {Tool: "Bash", Subject: "git diff"}},
		Scripts:  map[int]string{1: "verbatim-script"},
		Thoughts: []activity.Thought{{Text: "verbatim-thought"}}, Clipped: true,
	}}}
	store := NewStore(t.TempDir())
	srv := &Server{Store: store, Host: &fakeHost{timeline: &usecase.Timeline{Turns: []domain.Turn{turn}}}, Now: func() time.Time { return now }}
	_, token, err := store.CreateSession(t.Context(), "viewer", remote.LevelReadOnly, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/rpc", strings.NewReader(`{"op":"show","thread":"t"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "git diff") || strings.Contains(body, "verbatim") || strings.Contains(body, "clipped") {
		t.Fatal(rec.Code, body)
	}
	// Finished runs and live snapshots use other fields of the same response.
	full := host.Response{Outcome: &usecase.Outcome{Turn: turn}, Pending: &turn}
	raw, _ := json.Marshal(withoutVerbatim(full))
	if strings.Contains(string(raw), "verbatim") || strings.Count(string(raw), "git diff") != 2 {
		t.Fatal(string(raw))
	}
	if turn.Reply.Activity.Scripts[1] == "" || full.Outcome.Turn.Reply.Activity.Scripts[1] == "" {
		t.Fatal("shared turn was changed")
	}
}

func TestReusedLinkNameFindsTheNewLink(t *testing.T) {
	store := NewStore(t.TempDir())
	ctx := t.Context()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	add := func(token string) remote.EnvLink {
		t.Helper()
		link, err := store.AddLink(ctx, "prod", "https://hive.example", token, remote.LevelReadOnly, now)
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	revoke := func() {
		t.Helper()
		if ok, err := store.RevokeLink(ctx, "prod", now); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	old := add("first")
	revoke()
	if _, _, ok, err := store.GetLink("prod"); ok || err != nil {
		t.Error("found a revoked link by name", err)
	}
	next := add("second")
	if got, token, ok, err := store.GetLink("prod"); err != nil || !ok || got.ID != next.ID || token != "second" {
		t.Errorf("got link %s with token %q, want %s", got.ID, token, next.ID)
	}
	if got, _, ok, err := store.GetLink(old.ID); err != nil || !ok || got.RevokedAt.IsZero() {
		t.Error("an ID must still find its revoked link", got, ok, err)
	}
	revoke()
	if got, token, _, err := store.GetLink(next.ID); err != nil || got.RevokedAt.IsZero() || token != "" {
		t.Error("the new link was not revoked", got, err)
	}
}
