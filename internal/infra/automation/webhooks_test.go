package automation

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/webhook"
)

func TestWebhookReceiverEndToEnd(t *testing.T) {
	home := t.TempDir()
	store := NewWebhookStore(home)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	hook, err := store.CreateHook(context.Background(), webhook.Hook{
		Name:            "GitHub Issues",
		Project:         "/work/hive",
		Secret:          "top-secret",
		PromptTemplate:  "Triage {{event}} issue: {{issue.title}}",
		TargetKind:      webhook.TargetReuseThread,
		Enabled:         true,
		CoalesceSeconds: 10,
		RateLimitPerMin: 5,
		Filters:         []webhook.Filter{{Path: "action", Op: webhook.OpEquals, Value: "opened"}},
	}, now)
	if err != nil {
		t.Fatalf("CreateHook: %v", err)
	}

	disp := &fakeDispatcher{res: DispatchResult{ThreadID: "thr-wh-1", Reply: "Triaged"}}
	recv := &WebhookReceiver{
		Store:    store,
		Dispatch: disp,
		Now:      func() time.Time { return now },
	}
	h := recv.Handler()

	// 1. Invalid signature -> 401
	body := []byte(`{"action":"opened","issue":{"title":"/dangerous @opus $HOME"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/"+hook.ID, bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", w.Code)
	}

	// 2. Valid signature, matching filter -> 202 coalesced
	sig := webhook.Sign(hook.Secret, body)
	req = httptest.NewRequest(http.MethodPost, "/webhooks/"+hook.ID, bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", sig)
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("expected 202 coalesced, got %d: %s", w.Code, w.Body.String())
	}
	if len(disp.reqs) != 0 {
		t.Fatalf("expected 0 immediate dispatches while coalescing, got %d", len(disp.reqs))
	}

	// 3. Duplicate delivery -> 200 duplicate
	req = httptest.NewRequest(http.MethodPost, "/webhooks/"+hook.ID, bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", sig)
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"duplicate"`) {
		t.Fatalf("expected 200 duplicate, got %d: %s", w.Code, w.Body.String())
	}

	// 4. Advance clock past coalesce window & flush -> dispatches sanitized prompt!
	now = now.Add(11 * time.Second)
	n, err := recv.FlushDue(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("FlushDue = (%d, %v), want (1, nil)", n, err)
	}
	if len(disp.reqs) != 1 {
		t.Fatalf("expected 1 dispatched prompt, got %d", len(disp.reqs))
	}
	prompt := disp.reqs[0].Prompt
	if !strings.Contains(prompt, "<webhook_data>") || !strings.Contains(prompt, `\/dangerous \@opus \$HOME`) {
		t.Fatalf("expected sanitized webhook prompt, got %q", prompt)
	}

	// 5. Offline holding: set Dispatch=nil, receive immediate hook, then restore Dispatch and flush.
	hook2, err := store.CreateHook(context.Background(), webhook.Hook{
		Name:           "Immediate",
		Project:        "/work/hive",
		Secret:         "s2",
		PromptTemplate: "Alert: {{msg}}",
		TargetKind:     webhook.TargetNewThread,
		Enabled:        true,
	}, now)
	if err != nil {
		t.Fatalf("CreateHook2: %v", err)
	}
	recv.Dispatch = nil
	body2 := []byte(`{"msg":"server down"}`)
	rec, status, err := recv.Receive(context.Background(), hook2.ID, webhook.IncomingEvent{
		DeliveryID: "d-off-1",
		EventType:  "alert",
		Signature:  webhook.Sign("s2", body2),
		Body:       body2,
		ReceivedAt: now,
	})
	if err != nil || status != http.StatusAccepted || rec.Status != webhook.StatusQueued {
		t.Fatalf("expected offline queued delivery, got status=%d rec=%+v err=%v", status, rec, err)
	}
	recv.Dispatch = disp
	n, err = recv.FlushDue(context.Background())
	if err != nil || n != 1 || len(disp.reqs) != 2 {
		t.Fatalf("offline FlushDue = (%d, %v) reqs=%d", n, err, len(disp.reqs))
	}

	// 6. Delivery log records all deliveries.
	deliveries, err := store.ListDeliveries("", 50)
	if err != nil || len(deliveries) < 4 {
		t.Fatalf("expected >=4 delivery records, got %d err=%v", len(deliveries), err)
	}
}
