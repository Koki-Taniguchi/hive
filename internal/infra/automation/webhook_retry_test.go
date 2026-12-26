package automation

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/webhook"
)

type hookBench struct {
	*WebhookReceiver
	store WebhookStore
	hook  webhook.Hook
	now   time.Time
}

func newHookBench(t *testing.T, coalesce int, dispatch dispatchFunc) *hookBench {
	t.Helper()
	b := &hookBench{now: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}
	store := NewWebhookStore(t.TempDir())
	hook, err := store.CreateHook(t.Context(), webhook.Hook{
		Name: "hook", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true, CoalesceSeconds: coalesce,
	}, b.now)
	if err != nil {
		t.Fatal(err)
	}
	b.hook, b.store = hook, store
	b.WebhookReceiver = b.restart(dispatch)
	return b
}

// restart returns a receiver that knows only what is on disk.
func (b *hookBench) restart(dispatch dispatchFunc) *WebhookReceiver {
	return &WebhookReceiver{Store: b.store, Dispatch: dispatch, Now: func() time.Time { return b.now }}
}

func (b *hookBench) deliver(t *testing.T, ctx context.Context, id string) webhook.DeliveryRecord {
	t.Helper()
	body := []byte(`{"msg":"` + id + `"}`)
	rec, status, err := b.Receive(ctx, b.hook.ID, webhook.IncomingEvent{DeliveryID: id, Signature: webhook.Sign("s", body), Body: body, ReceivedAt: b.now})
	if err != nil || status != http.StatusAccepted && status != http.StatusOK {
		t.Fatal(status, err)
	}
	return rec
}

// copyOf leaves out the locks, which end with the process.
func copyOf(t *testing.T, s WebhookStore) WebhookStore {
	t.Helper()
	next := NewWebhookStore(t.TempDir())
	if err := os.Mkdir(next.store.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{webhooksFile, webhookSecretsFile} {
		raw, err := os.ReadFile(filepath.Join(s.store.Dir, name))
		if err == nil {
			err = os.WriteFile(filepath.Join(next.store.Dir, name), raw, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return next
}

func flush(t *testing.T, r *WebhookReceiver) {
	t.Helper()
	if _, err := r.FlushDue(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFailedWebhookBatchIsTriedAgain(t *testing.T) {
	for _, coalesce := range []int{0, 10} {
		var reqs []DispatchRequest
		dispatch := func(_ context.Context, req DispatchRequest) (DispatchResult, error) {
			reqs = append(reqs, req)
			if len(reqs) < 3 {
				return DispatchResult{}, errors.New("busy")
			}
			return DispatchResult{ThreadID: "thr"}, nil
		}
		b := newHookBench(t, coalesce, dispatch)
		b.deliver(t, t.Context(), "d1")
		b.now = b.now.Add(time.Minute)
		if coalesce != 0 {
			flush(t, b.WebhookReceiver)
		}
		if rec := b.deliver(t, t.Context(), "d1"); rec.Status != webhook.StatusDuplicate {
			t.Fatal(rec)
		}
		for range 4 { // a restart must not lose the batch
			flush(t, b.restart(dispatch))
		}
		if len(reqs) != 3 || !strings.Contains(reqs[2].Prompt, "d1") {
			t.Fatalf("coalesce %d: dispatched %d times, want 3", coalesce, len(reqs))
		}
		if reqs[0].Key != reqs[1].Key || reqs[0].Key != reqs[2].Key {
			t.Error("each try needs the same key", reqs)
		}
		log, err := b.Store.ListDeliveries(b.hook.ID, 1)
		if err != nil || log[0].Status != webhook.StatusDispatched || log[0].ThreadID != "thr" {
			t.Error(log, err)
		}
	}
}

func TestWebhookBatchIsGivenUpAfterSomeTries(t *testing.T) {
	tries := 0
	b := newHookBench(t, 10, func(context.Context, DispatchRequest) (DispatchResult, error) {
		tries++
		return DispatchResult{}, errors.New("no such model")
	})
	b.deliver(t, t.Context(), "d1")
	b.now = b.now.Add(time.Minute)
	for range maxDispatchTries + 3 {
		flush(t, b.WebhookReceiver)
	}
	if tries != maxDispatchTries {
		t.Errorf("tried %d times, want %d", tries, maxDispatchTries)
	}
	log, err := b.Store.ListDeliveries(b.hook.ID, 0)
	if err != nil || log[0].Status != webhook.StatusFailed || !strings.Contains(log[0].Reason, "gave up after 5 tries: no such model") {
		t.Fatal(log, err)
	}
	if failed := slices.DeleteFunc(log, func(r webhook.DeliveryRecord) bool { return r.Status != webhook.StatusFailed }); len(failed) != 1 {
		t.Error("only the last try is a failure", failed)
	}
}

func TestCrashDuringWebhookDispatchKeepsTheBatch(t *testing.T) {
	for _, coalesce := range []int{0, 10} {
		var b *hookBench
		var keys []string
		b = newHookBench(t, coalesce, func(_ context.Context, req DispatchRequest) (DispatchResult, error) {
			keys = append(keys, req.Key)
			// hive dies here: the next server starts from what is on disk.
			next := *b
			next.store = copyOf(t, b.store)
			flush(t, next.restart(func(_ context.Context, req DispatchRequest) (DispatchResult, error) {
				keys = append(keys, req.Key)
				return DispatchResult{ThreadID: "thr"}, nil
			}))
			return DispatchResult{ThreadID: "thr"}, nil
		})
		b.deliver(t, t.Context(), "d1")
		b.now = b.now.Add(time.Minute)
		flush(t, b.WebhookReceiver)
		if len(keys) != 2 || keys[0] != keys[1] {
			t.Errorf("coalesce %d: keys %q, want the same one twice", coalesce, keys)
		}
	}
}

func TestWebhookBatchIsDispatchedByOneSide(t *testing.T) {
	var b *hookBench
	count := 0
	b = newHookBench(t, 0, func(context.Context, DispatchRequest) (DispatchResult, error) {
		count++
		if count == 1 {
			flush(t, b.WebhookReceiver) // the loop ticks while a request dispatches
		}
		return DispatchResult{ThreadID: "thr"}, nil
	})
	b.deliver(t, t.Context(), "d1")
	flush(t, b.WebhookReceiver)
	if count != 1 {
		t.Errorf("dispatched %d times", count)
	}
}

func TestStoppedWebhookDispatchIsNotATry(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	count := 0
	b := newHookBench(t, 0, func(run context.Context, _ DispatchRequest) (DispatchResult, error) {
		count++
		stop()
		return DispatchResult{}, run.Err()
	})
	if rec := b.deliver(t, ctx, "d1"); rec.Status != webhook.StatusQueued {
		t.Fatal(rec)
	}
	doc, err := b.Store.readDoc()
	if err != nil || len(doc.OfflineQueue) != 1 || doc.OfflineQueue[0].Tries != 0 {
		t.Fatal(doc.OfflineQueue, err)
	}
	if _, err := b.FlushDue(ctx); !errors.Is(err, context.Canceled) || count != 1 {
		t.Error("dispatched while stopping", count, err)
	}
	// A batch for a disabled hook has no destination any more.
	if _, err := b.Store.SetEnabled(t.Context(), b.hook.ID, false, b.now); err != nil {
		t.Fatal(err)
	}
	flush(t, b.WebhookReceiver)
	if doc, err = b.Store.readDoc(); err != nil || len(doc.OfflineQueue) != 0 || count != 1 {
		t.Error(doc.OfflineQueue, count, err)
	}
}

// GitHub closes the connection after 10 seconds, long before most turns end.
func TestWebhookTurnOutlivesTheConnectionOfTheSender(t *testing.T) {
	started, left := make(chan struct{}), make(chan struct{})
	interrupted := make(chan error, 1)
	b := newHookBench(t, 0, func(ctx context.Context, _ DispatchRequest) (DispatchResult, error) {
		close(started)
		<-left
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
		interrupted <- ctx.Err()
		return DispatchResult{ThreadID: "thr"}, ctx.Err()
	})
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	body := `{"msg":"hello"}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/webhooks/"+b.hook.ID, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hub-Signature-256", webhook.Sign("s", []byte(body)))
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	<-started
	leave()
	<-gone
	close(left)
	if err := <-interrupted; err != nil {
		t.Fatalf("the turn ended with the connection: %v", err)
	}
}

func TestWebhookSaveFailureReturns503AndAllowsRetry(t *testing.T) {
	failDispatch := true
	var dispatched []string
	dispatch := func(_ context.Context, req DispatchRequest) (DispatchResult, error) {
		if failDispatch {
			return DispatchResult{}, errors.New("dispatcher unavailable")
		}
		dispatched = append(dispatched, req.Key)
		return DispatchResult{ThreadID: "thr"}, nil
	}
	b := newHookBench(t, 0, dispatch)
	h := b.Handler()

	// Three ~380 KB deliveries exceed the 1 MiB private.Store document limit.
	bigVal := strings.Repeat("a", 380*1024)
	post := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		body := []byte(`{"msg":"` + id + `:` + bigVal + `"}`)
		req := httptest.NewRequest(http.MethodPost, "/webhooks/"+b.hook.ID, bytes.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", webhook.Sign("s", body))
		req.Header.Set("X-GitHub-Delivery", id)
		req.Header.Set("X-GitHub-Event", "push")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	if w := post("big-1"); w.Code != http.StatusAccepted {
		t.Fatalf("big-1 status = %d, want 202: %s", w.Code, w.Body.String())
	}
	if w := post("big-2"); w.Code != http.StatusAccepted {
		t.Fatalf("big-2 status = %d, want 202: %s", w.Code, w.Body.String())
	}
	if w := post("big-3"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("big-3 status = %d, want 503 when state file exceeds limit: %s", w.Code, w.Body.String())
	}

	doc, err := b.Store.readDoc()
	if err != nil || len(doc.OfflineQueue) != 2 {
		t.Fatalf("on-disk offline queue len = %d (err=%v), want 2", len(doc.OfflineQueue), err)
	}

	// Recover dispatcher and drain the first two batches so disk space frees up.
	failDispatch = false
	flush(t, b.WebhookReceiver)
	if len(dispatched) != 2 {
		t.Fatalf("dispatched after recovery = %d, want 2", len(dispatched))
	}

	// Sender retries big-3 with the same delivery ID: must not be treated as a duplicate.
	if w := post("big-3"); w.Code != http.StatusAccepted {
		t.Fatalf("retry big-3 status = %d, want 202: %s", w.Code, w.Body.String())
	}
	if len(dispatched) != 3 {
		t.Fatalf("total dispatched = %d, want 3", len(dispatched))
	}
}

func TestWebhookFlushSaveFailureKeepsDiskState(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	store := NewWebhookStore(home)
	immediate, err := store.CreateHook(t.Context(), webhook.Hook{
		Name: "imm", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	coalesced, err := store.CreateHook(t.Context(), webhook.Hook{
		Name: "coal", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true, CoalesceSeconds: 10,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	recv := &WebhookReceiver{Store: store, Now: func() time.Time { return now }}
	send := func(hookID, id string) {
		t.Helper()
		body := []byte(`{"msg":"` + id + `"}`)
		_, status, err := recv.Receive(t.Context(), hookID, webhook.IncomingEvent{
			DeliveryID: id, Signature: webhook.Sign("s", body), Body: body, ReceivedAt: now,
		})
		if err != nil || status != http.StatusAccepted {
			t.Fatalf("deliver %s: status=%d err=%v", id, status, err)
		}
	}
	send(immediate.ID, "d-held")
	send(coalesced.ID, "d-coal")

	// Advance past coalesce window, then make userdata read-only so saving fails.
	now = now.Add(time.Minute)
	userdata := filepath.Join(home, "userdata")
	if err := os.Chmod(userdata, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(userdata, 0700) })

	_, flushErr := recv.FlushDue(t.Context())
	if flushErr == nil {
		t.Fatal("FlushDue succeeded despite read-only userdata dir, want error")
	}
	if err := os.Chmod(userdata, 0700); err != nil {
		t.Fatal(err)
	}

	// Nothing on disk was lost: both the held batch and the pending batch remain.
	doc, err := store.readDoc()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.OfflineQueue) != 1 || len(doc.PendingBatches) != 1 {
		t.Fatalf("disk state after failed flush: offline=%d pending=%d, want 1 and 1", len(doc.OfflineQueue), len(doc.PendingBatches))
	}

	// Once writable again, both batches dispatch cleanly.
	var prompts []string
	recv.Dispatch = dispatchFunc(func(_ context.Context, req DispatchRequest) (DispatchResult, error) {
		prompts = append(prompts, req.Prompt)
		return DispatchResult{ThreadID: "thr"}, nil
	})
	flush(t, recv)
	if len(prompts) != 2 {
		t.Fatalf("dispatched %d batches after recovery, want 2: %v", len(prompts), prompts)
	}
}

func TestTwoWebhookReceiversPreserveEachOthersState(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	store := NewWebhookStore(home)
	immHook, err := store.CreateHook(t.Context(), webhook.Hook{
		Name: "imm", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	coalHook, err := store.CreateHook(t.Context(), webhook.Hook{
		Name: "coal", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true, CoalesceSeconds: 30,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	// r1 loads initial empty state via an idle tick (like hive serve's background loop).
	r1 := &WebhookReceiver{Store: store, Now: func() time.Time { return now }}
	flush(t, r1)

	// r2 (like hive webhook serve / test) accepts a held batch and a coalesced batch.
	r2 := &WebhookReceiver{Store: store, Now: func() time.Time { return now }}
	deliver := func(r *WebhookReceiver, hookID, id string) (webhook.DeliveryRecord, int) {
		t.Helper()
		body := []byte(`{"msg":"` + id + `"}`)
		rec, status, err := r.Receive(t.Context(), hookID, webhook.IncomingEvent{
			DeliveryID: id, Signature: webhook.Sign("s", body), Body: body, ReceivedAt: now,
		})
		if err != nil {
			t.Fatalf("deliver %s: %v", id, err)
		}
		return rec, status
	}
	deliver(r2, immHook.ID, "r2-held")
	deliver(r2, coalHook.ID, "r2-coal")

	// r1's idle tick must NOT delete r2's held batch, pending batch, or dedup entries.
	flush(t, r1)

	doc, err := store.readDoc()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.OfflineQueue) != 1 {
		t.Fatalf("offline queue after r1 idle tick = %d, want 1", len(doc.OfflineQueue))
	}
	if len(doc.PendingBatches) != 1 {
		t.Fatalf("pending batches after r1 idle tick = %d, want 1", len(doc.PendingBatches))
	}

	// r1 must see r2's dedup entry too.
	if rec, status := deliver(r1, immHook.ID, "r2-held"); status != http.StatusOK || rec.Status != webhook.StatusDuplicate {
		t.Fatalf("r1 duplicate check = (%d, %s), want (200, duplicate)", status, rec.Status)
	}

	// r1 adding its own held batch preserves r2's held batch and pending batch.
	deliver(r1, immHook.ID, "r1-held")
	doc, err = store.readDoc()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.OfflineQueue) != 2 || len(doc.PendingBatches) != 1 {
		t.Fatalf("after r1 receive: offline=%d pending=%d, want 2 and 1", len(doc.OfflineQueue), len(doc.PendingBatches))
	}
}

func TestTwoWebhookReceiversDoNotDispatchSameBatchTwice(t *testing.T) {
	for _, coalesce := range []int{0, 10} {
		var r1, r2 *WebhookReceiver
		count := 0
		b := newHookBench(t, coalesce, nil)
		r1 = &WebhookReceiver{
			Store: b.store,
			Now:   func() time.Time { return b.now },
			Dispatch: dispatchFunc(func(context.Context, DispatchRequest) (DispatchResult, error) {
				count++
				if count == 1 {
					// While r1 is dispatching, r2 ticks on the same store.
					flush(t, r2)
				}
				return DispatchResult{ThreadID: "thr"}, nil
			}),
		}
		r2 = &WebhookReceiver{
			Store: b.store,
			Now:   func() time.Time { return b.now },
			Dispatch: dispatchFunc(func(context.Context, DispatchRequest) (DispatchResult, error) {
				count++
				return DispatchResult{ThreadID: "thr"}, nil
			}),
		}
		body := []byte(`{"msg":"once"}`)
		if _, status, err := r1.Receive(t.Context(), b.hook.ID, webhook.IncomingEvent{
			DeliveryID: "d-once", Signature: webhook.Sign("s", body), Body: body, ReceivedAt: b.now,
		}); err != nil || status != http.StatusAccepted {
			t.Fatalf("coalesce %d: receive status=%d err=%v", coalesce, status, err)
		}
		if coalesce != 0 {
			b.now = b.now.Add(time.Minute)
			flush(t, r1)
		}
		flush(t, r2)
		if count != 1 {
			t.Errorf("coalesce %d: dispatched %d times across two receivers, want 1", coalesce, count)
		}
	}
}

func TestAcceptedWebhookBatchesCanAlwaysBeSaved(t *testing.T) {
	sent := 0
	b := newHookBench(t, 10, func(context.Context, DispatchRequest) (DispatchResult, error) {
		sent++
		return DispatchResult{ThreadID: "thr"}, nil
	})
	accepted := 0
	for _, n := range []int{60201, 100} { // the file indents every number
		body := []byte(`{"msg":[1` + strings.Repeat(",1", n) + `]}`)
		if _, status, _ := b.Receive(t.Context(), b.hook.ID, webhook.IncomingEvent{Signature: webhook.Sign("s", body), Body: body, ReceivedAt: b.now}); status == http.StatusAccepted {
			accepted++
		}
		b.now = b.now.Add(time.Minute)
		flush(t, b.WebhookReceiver)
	}
	if accepted != 1 || sent != 1 {
		t.Errorf("accepted %d, sent %d", accepted, sent)
	}
}

func TestFilteredDeliveriesLeaveRoomForAcceptedBatches(t *testing.T) {
	sent := 0
	b := newHookBench(t, 10, func(context.Context, DispatchRequest) (DispatchResult, error) {
		sent++
		return DispatchResult{ThreadID: "thr"}, nil
	})
	filtered, err := b.store.CreateHook(t.Context(), webhook.Hook{
		Name: "filtered", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true,
		Filters: []webhook.Filter{{Path: "kind", Op: webhook.OpEquals, Value: "x"}},
	}, b.now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ hook, id, body string }{
		{b.hook.ID, "big", `{"msg":[1` + strings.Repeat(",1", 50000) + `]}`},
		{filtered.ID, strings.Repeat("d", 175000), `{"msg":1}`},
	} {
		body := []byte(d.body)
		if _, status, err := b.Receive(t.Context(), d.hook, webhook.IncomingEvent{DeliveryID: d.id, Signature: webhook.Sign("s", body), Body: body, ReceivedAt: b.now}); err != nil || status >= 300 {
			t.Fatal(status, err)
		}
	}
	b.now = b.now.Add(time.Minute)
	flush(t, b.WebhookReceiver)
	if sent != 1 {
		t.Errorf("sent %d", sent)
	}
}

func TestHeldWebhookBatchesDoNotWaitForASave(t *testing.T) {
	b := newHookBench(t, 0, nil)
	b.WebhookReceiver.Dispatch = nil
	b.deliver(t, t.Context(), "held")
	coalesced, err := b.store.CreateHook(t.Context(), webhook.Hook{
		Name: "coal", Project: "/work/hive", Secret: "s", PromptTemplate: "{{msg}}", Enabled: true, CoalesceSeconds: 10,
	}, b.now)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"msg":"open"}`)
	if _, _, err := b.Receive(t.Context(), coalesced.ID, webhook.IncomingEvent{Signature: webhook.Sign("s", body), Body: body, ReceivedAt: b.now}); err != nil {
		t.Fatal(err)
	}
	b.now = b.now.Add(time.Minute)
	sent := 0
	b.WebhookReceiver.Dispatch = dispatchFunc(func(context.Context, DispatchRequest) (DispatchResult, error) {
		sent++
		return DispatchResult{ThreadID: "thr"}, nil
	})
	blocker := filepath.Join(b.store.store.Dir, "."+webhooksFile+".new") // where a save starts
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.FlushDue(t.Context()); err == nil || sent != 1 {
		t.Errorf("sent %d, err %v", sent, err)
	}
}
