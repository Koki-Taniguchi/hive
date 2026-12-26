package automation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/webhook"
)

const (
	webhooksFile          = "webhooks.json"
	webhookSecretsFile    = "webhook_secrets.json"
	webhookDeliveriesFile = "webhook_deliveries.json"
	maxDeliveryRecords    = 200
	maxWebhookBodyBytes   = 512 << 10
	maxDispatchTries      = 5
	spareBytes            = 64 << 10 // of webhooks.json, for changed hooks and retries
)

type webhookSecretsDocument struct {
	Version int               `json:"version"`
	Secrets map[string]string `json:"secrets"`
}

// OfflineBatch is a verified webhook batch held on disk until it is dispatched,
// also while the dispatcher is unavailable (CFG-10). The sender cannot deliver
// it again, because its delivery ID is already known.
type OfflineBatch struct {
	ID       string               `json:"id"`
	HookID   string               `json:"hook_id"`
	Batch    webhook.PendingBatch `json:"batch"`
	QueuedAt time.Time            `json:"queued_at"`
	Tries    int                  `json:"tries,omitempty"`
}

type webhookDocument struct {
	Version        int                    `json:"version"`
	Hooks          []webhook.Hook         `json:"hooks"`
	Dedup          []webhook.DedupEntry   `json:"dedup,omitempty"`
	PendingBatches []webhook.PendingBatch `json:"pending_batches,omitempty"`
	OfflineQueue   []OfflineBatch         `json:"offline_queue,omitempty"`
}

type deliveriesDocument struct {
	Version    int                      `json:"version"`
	Deliveries []webhook.DeliveryRecord `json:"deliveries"`
}

// WebhookStore persists webhook definitions, dedup/coalescing state, offline
// held batches, and bounded delivery history under <HIVE_HOME>/userdata/.
type WebhookStore struct {
	store private.Store
}

func NewWebhookStore(home string) WebhookStore {
	return WebhookStore{store: private.Store{Dir: filepath.Join(home, "userdata")}}
}

func (s WebhookStore) readDoc() (webhookDocument, error) {
	var doc webhookDocument
	err := s.store.Read(webhooksFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return webhookDocument{Version: 1}, nil
	}
	return doc, err
}

func (s WebhookStore) readSecrets() (map[string]string, error) {
	var doc webhookSecretsDocument
	err := s.store.Read(webhookSecretsFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if doc.Secrets == nil {
		return map[string]string{}, nil
	}
	return doc.Secrets, nil
}

func (s WebhookStore) setSecret(ctx context.Context, id, secret string) error {
	return s.store.Locked(ctx, webhookSecretsFile, func(d private.Document) error {
		var doc webhookSecretsDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		if doc.Secrets == nil {
			doc.Secrets = map[string]string{}
		}
		if secret == "" {
			delete(doc.Secrets, id)
		} else {
			doc.Secrets[id] = secret
		}
		return d.Write(doc)
	})
}

func (s WebhookStore) ListHooks() ([]webhook.Hook, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	secrets, err := s.readSecrets()
	if err != nil {
		return nil, err
	}
	out := slices.Clone(doc.Hooks)
	for i := range out {
		if sec := secrets[out[i].ID]; sec != "" {
			out[i].Secret = sec
		}
	}
	slices.SortFunc(out, func(a, b webhook.Hook) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s WebhookStore) GetHook(id string) (webhook.Hook, bool, error) {
	doc, err := s.readDoc()
	if err != nil {
		return webhook.Hook{}, false, err
	}
	secrets, err := s.readSecrets()
	if err != nil {
		return webhook.Hook{}, false, err
	}
	for _, h := range doc.Hooks {
		if h.ID == id {
			if sec := secrets[h.ID]; sec != "" {
				h.Secret = sec
			}
			return h, true, nil
		}
	}
	return webhook.Hook{}, false, nil
}

func (s WebhookStore) CreateHook(ctx context.Context, hook webhook.Hook, now time.Time) (webhook.Hook, error) {
	if strings.TrimSpace(hook.ID) == "" {
		hook.ID = newID("wh")
	}
	if strings.TrimSpace(hook.Secret) == "" {
		var raw [24]byte
		_, _ = rand.Read(raw[:])
		hook.Secret = hex.EncodeToString(raw[:])
	}
	if hook.TargetKind == "" {
		hook.TargetKind = webhook.TargetNewThread
	}
	if err := hook.Validate(); err != nil {
		return webhook.Hook{}, err
	}
	if hook.Created.IsZero() {
		hook.Created = now
	}
	hook.Updated = now
	// NFR-06: store secrets outside the main webhook config document.
	secret := hook.Secret
	stored := hook
	stored.Secret = ""
	err := s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		for _, existing := range doc.Hooks {
			if existing.ID == stored.ID {
				return fmt.Errorf("webhook %q already exists", stored.ID)
			}
		}
		doc.Hooks = append(doc.Hooks, stored)
		return d.Write(doc)
	})
	if err != nil {
		return webhook.Hook{}, err
	}
	if err := s.setSecret(ctx, hook.ID, secret); err != nil {
		return webhook.Hook{}, err
	}
	return hook, nil
}

func (s WebhookStore) SaveHook(ctx context.Context, hook webhook.Hook, now time.Time) (webhook.Hook, error) {
	if err := hook.Validate(); err != nil {
		return webhook.Hook{}, err
	}
	hook.Updated = now
	secret := hook.Secret
	stored := hook
	stored.Secret = ""
	err := s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return ErrNotFound
			}
			return err
		}
		for i, existing := range doc.Hooks {
			if existing.ID == stored.ID {
				stored.Created = existing.Created
				hook.Created = existing.Created
				doc.Hooks[i] = stored
				return d.Write(doc)
			}
		}
		return ErrNotFound
	})
	if err != nil {
		return webhook.Hook{}, err
	}
	if secret != "" {
		if err := s.setSecret(ctx, hook.ID, secret); err != nil {
			return webhook.Hook{}, err
		}
	}
	return hook, nil
}

func (s WebhookStore) SetEnabled(ctx context.Context, id string, enabled bool, now time.Time) (webhook.Hook, error) {
	var updated webhook.Hook
	err := s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return ErrNotFound
			}
			return err
		}
		for i, h := range doc.Hooks {
			if h.ID == id {
				h.Enabled = enabled
				h.Updated = now
				doc.Hooks[i] = h
				updated = h
				return d.Write(doc)
			}
		}
		return ErrNotFound
	})
	return updated, err
}

func (s WebhookStore) DeleteHook(ctx context.Context, id string) (bool, error) {
	deleted := false
	err := s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, h := range doc.Hooks {
			if h.ID == id {
				doc.Hooks = slices.Delete(doc.Hooks, i, i+1)
				deleted = true
				return d.Write(doc)
			}
		}
		return nil
	})
	if deleted {
		_ = s.setSecret(ctx, id, "")
	}
	return deleted, err
}

func (s WebhookStore) BindThread(ctx context.Context, id, threadID string, now time.Time) error {
	if strings.TrimSpace(threadID) == "" {
		return nil
	}
	return s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil {
			return err
		}
		for i, h := range doc.Hooks {
			if h.ID == id && h.ThreadID == "" && (h.TargetKind == webhook.TargetReuseThread || h.TargetKind == webhook.TargetFreshSession) {
				h.ThreadID = threadID
				h.Updated = now
				doc.Hooks[i] = h
				return d.Write(doc)
			}
		}
		return nil
	})
}

// hookState is what deliveries change in the document.
type hookState struct {
	dedup     webhook.Deduplicator
	coalescer webhook.Coalescer
	offline   []OfflineBatch
	accepting bool // a new delivery, which must leave room for the earlier ones
}

func (st *hookState) find(id string) int {
	return slices.IndexFunc(st.offline, func(b OfflineBatch) bool { return b.ID == id })
}

// hold queues a batch until it is dispatched.
func (st *hookState) hold(batch webhook.PendingBatch, now time.Time) OfflineBatch {
	held := OfflineBatch{ID: newID("off"), HookID: batch.HookID, Batch: batch, QueuedAt: now}
	st.offline = append(st.offline, held)
	return held
}

// updateState edits the state on disk, because `hive serve` and `hive webhook
// serve` can share it. Nothing has changed if it returns an error. edit reports
// whether there is something to save.
func (s WebhookStore) updateState(ctx context.Context, now time.Time, edit func(*hookState) (bool, error)) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	return s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		st := hookState{offline: doc.OfflineQueue}
		st.dedup.Import(doc.Dedup)
		st.coalescer.Restore(doc.PendingBatches)
		if changed, err := edit(&st); err != nil || !changed {
			return err
		}
		st.dedup.Prune(now)
		doc.Version = 1
		doc.Dedup = st.dedup.Export()
		doc.PendingBatches = st.coalescer.Pending()
		doc.OfflineQueue = st.offline
		if st.accepting {
			// The open batches need more space once they move to the queue.
			later := hookState{offline: slices.Clone(st.offline)}
			for _, b := range doc.PendingBatches {
				later.hold(b, now)
			}
			moved := doc
			moved.PendingBatches, moved.OfflineQueue = nil, later.offline
			if err := private.Fits(moved, spareBytes); err != nil {
				return err
			}
		}
		return d.Write(doc)
	})
}

// claim keeps every other receiver, also in another process, from dispatching
// the batch until release.
func (s WebhookStore) claim(id string) (release func(), err error) {
	return s.store.TryLock("webhook_" + id)
}

func (s WebhookStore) AppendDelivery(ctx context.Context, rec webhook.DeliveryRecord) error {
	if rec.ID == "" {
		rec.ID = newID("dlv")
	}
	return s.store.Locked(ctx, webhookDeliveriesFile, func(d private.Document) error {
		var doc deliveriesDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		doc.Deliveries = append(doc.Deliveries, rec)
		if len(doc.Deliveries) > maxDeliveryRecords {
			doc.Deliveries = doc.Deliveries[len(doc.Deliveries)-maxDeliveryRecords:]
		}
		return d.Write(doc)
	})
}

func (s WebhookStore) ListDeliveries(hookID string, limit int) ([]webhook.DeliveryRecord, error) {
	var doc deliveriesDocument
	err := s.store.Read(webhookDeliveriesFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []webhook.DeliveryRecord
	for _, rec := range slices.Backward(doc.Deliveries) {

		if hookID != "" && rec.HookID != hookID {
			continue
		}
		out = append(out, rec)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// WebhookReceiver verifies, deduplicates, rate-limits, filters, coalesces,
// persists offline deliveries, and dispatches webhook prompts to hive threads.
type WebhookReceiver struct {
	Store    WebhookStore
	Dispatch Dispatcher
	Now      func() time.Time
	Interval time.Duration

	mu      sync.Mutex
	limiter webhook.RateLimiter
}

func (r *WebhookReceiver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now().UTC()
}

// Receive processes one incoming webhook delivery and returns the recorded
// delivery, the HTTP status code, and any internal error.
func (r *WebhookReceiver) Receive(ctx context.Context, hookID string, ev webhook.IncomingEvent) (webhook.DeliveryRecord, int, error) {
	now := ev.ReceivedAt
	if now.IsZero() {
		now = r.now()
	}
	hook, ok, err := r.Store.GetHook(hookID)
	if err != nil {
		return webhook.DeliveryRecord{}, http.StatusInternalServerError, err
	}
	if !ok {
		return webhook.DeliveryRecord{}, http.StatusNotFound, ErrNotFound
	}
	rec := webhook.DeliveryRecord{
		ID:         newID("dlv"),
		HookID:     hook.ID,
		DeliveryID: ev.DeliveryID,
		EventType:  ev.EventType,
		ReceivedAt: now,
	}
	if !hook.Enabled {
		rec.Status = webhook.StatusFiltered
		rec.Reason = "webhook is disabled"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusAccepted, nil
	}

	r.mu.Lock()
	allowed := r.limiter.Allow(hook.ID, hook.RateLimitPerMin, now)
	r.limiter.Prune(now)
	r.mu.Unlock()
	if !allowed {
		rec.Status = webhook.StatusRateLimited
		rec.Reason = "rate limit exceeded"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusTooManyRequests, nil
	}

	if !webhook.VerifySignature(hook.Secret, ev.Body, ev.Signature) {
		rec.Status = webhook.StatusInvalidSignature
		rec.Reason = "HMAC-SHA256 signature verification failed"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusUnauthorized, nil
	}

	var payload map[string]any
	if len(strings.TrimSpace(string(ev.Body))) > 0 {
		if err := json.Unmarshal(ev.Body, &payload); err != nil {
			rec.Status = webhook.StatusFailed
			rec.Reason = "invalid JSON payload"
			_ = r.Store.AppendDelivery(ctx, rec)
			return rec, http.StatusBadRequest, nil
		}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	rec.PayloadSummary = summarizePayload(ev.EventType, payload)

	wanted := webhook.MatchFilters(hook.Filters, ev.EventType, payload)

	var repeat, queued bool
	var held OfflineBatch
	release := func() {}
	err = r.Store.updateState(ctx, now, func(st *hookState) (bool, error) {
		st.accepting = true
		if repeat = st.dedup.Seen(hook.ID, ev.DeliveryID, ev.Body, now); repeat || !wanted {
			return !repeat, nil
		}
		var ready *webhook.PendingBatch
		ready, queued = st.coalescer.Add(hook, webhook.BatchItem{
			DeliveryID: ev.DeliveryID,
			EventType:  ev.EventType,
			Payload:    payload,
			ReceivedAt: now,
		}, now)
		if ready == nil {
			return true, nil
		}
		held = st.hold(*ready, now)
		unlock, err := r.Store.claim(held.ID) // before others can see the batch
		if err != nil {
			return false, err
		}
		release = unlock
		return true, nil
	})
	defer func() { release() }()
	switch {
	case repeat:
		rec.Status = webhook.StatusDuplicate
		rec.Reason = "duplicate delivery within 7d window"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusOK, nil
	case !wanted:
		rec.Status = webhook.StatusFiltered
		rec.Reason = "did not match filter rules"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusOK, nil
	case err != nil:
		// The sender has to deliver it again.
		err = fmt.Errorf("could not save the delivery: %w", err)
		rec.Status = webhook.StatusFailed
		rec.Reason = err.Error()
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusServiceUnavailable, err
	}

	if held.ID != "" {
		dispatchedRec := r.dispatchBatch(ctx, hook, held, rec, now)
		if !queued {
			return dispatchedRec, http.StatusAccepted, nil
		}
	}

	rec.Status = webhook.StatusCoalesced
	rec.Reason = fmt.Sprintf("coalescing for %ds", hook.CoalesceSeconds)
	_ = r.Store.AppendDelivery(ctx, rec)
	return rec, http.StatusAccepted, nil
}

// dispatchBatch sends a claimed batch and saves what became of it.
func (r *WebhookReceiver) dispatchBatch(ctx context.Context, hook webhook.Hook, held OfflineBatch, rec webhook.DeliveryRecord, now time.Time) webhook.DeliveryRecord {
	var res DispatchResult
	var err error
	if r.Dispatch != nil {
		threadID := ""
		if hook.TargetKind == webhook.TargetReuseThread || hook.TargetKind == webhook.TargetFreshSession {
			threadID = hook.ThreadID
		}
		res, err = r.Dispatch.Dispatch(ctx, DispatchRequest{
			ThreadID:     threadID,
			FreshSession: hook.TargetKind == webhook.TargetFreshSession,
			Project:      hook.Project,
			Prompt:       webhook.RenderBatchPrompt(hook.PromptTemplate, held.Batch.Events),
			Provider:     hook.Provider,
			Model:        hook.Model,
			Effort:       hook.Effort,
			Mode:         hook.Mode,
			// Every try has the same key, so the journal starts one turn at most.
			Key: "whrun_" + held.ID,
		})
	}
	stopped := err != nil && ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()

	switch {
	case r.Dispatch == nil:
		rec.Status = webhook.StatusQueued
		rec.Reason = "held offline until server is available"
	case stopped:
		rec.Status = webhook.StatusQueued
		rec.Reason = "interrupted, will be tried again"
	case err != nil && held.Tries+1 < maxDispatchTries:
		held.Tries++
		rec.Status = webhook.StatusQueued
		rec.Reason = fmt.Sprintf("try %d of %d failed: %v", held.Tries, maxDispatchTries, err)
	case err != nil:
		rec.Status = webhook.StatusFailed
		rec.Reason = fmt.Sprintf("gave up after %d tries: %v", maxDispatchTries, err)
	default:
		rec.Status = webhook.StatusDispatched
		rec.ThreadID = res.ThreadID
		rec.DispatchedAt = now
	}
	// If this fails, the batch is sent again with the same key.
	_ = r.Store.updateState(ctx, now, func(st *hookState) (bool, error) {
		i := st.find(held.ID)
		if i < 0 {
			return false, nil
		}
		if rec.Status == webhook.StatusQueued {
			st.offline[i].Tries = held.Tries
		} else {
			st.offline = slices.Delete(st.offline, i, i+1)
		}
		return true, nil
	})
	if rec.ThreadID != "" {
		_ = r.Store.BindThread(ctx, hook.ID, rec.ThreadID, now)
	}
	_ = r.Store.AppendDelivery(ctx, rec)
	return rec
}

// FlushDue dispatches the held batches and any coalesced batches whose window
// has closed, each to its configured thread. A batch stays on disk until then.
func (r *WebhookReceiver) FlushDue(ctx context.Context) (int, error) {
	now := r.now()
	var waiting, due []OfflineBatch
	err := r.Store.updateState(ctx, now, func(st *hookState) (bool, error) {
		waiting = slices.Clone(st.offline)
		for _, b := range st.coalescer.FlushDue(now) {
			due = append(due, st.hold(b, now))
		}
		return len(due) > 0, nil
	})
	if r.Dispatch == nil {
		return 0, err
	}
	if err == nil { // or they are still open on disk
		waiting = append(waiting, due...)
	}

	dispatched := 0
	for _, held := range waiting {
		if ctx.Err() != nil {
			return dispatched, ctx.Err()
		}
		if r.replay(ctx, held.ID, now) {
			dispatched++
		}
	}
	return dispatched, err
}

// replay dispatches a held batch unless another receiver has it.
func (r *WebhookReceiver) replay(ctx context.Context, id string, now time.Time) bool {
	release, err := r.Store.claim(id)
	if err != nil {
		return false
	}
	defer release()
	// It may have been sent, or tried once more, before the claim.
	doc, err := r.Store.readDoc()
	if err != nil {
		return false
	}
	st := hookState{offline: doc.OfflineQueue}
	i := st.find(id)
	if i < 0 {
		return false
	}
	held := st.offline[i]
	hook, ok, err := r.Store.GetHook(held.HookID)
	if err != nil {
		return false
	}
	if !ok || !hook.Enabled { // nobody can receive it
		_ = r.Store.updateState(ctx, now, func(st *hookState) (bool, error) {
			st.offline = slices.DeleteFunc(st.offline, func(b OfflineBatch) bool { return b.ID == id })
			return true, nil
		})
		return false
	}
	rec := webhook.DeliveryRecord{
		ID:         newID("dlv"),
		HookID:     hook.ID,
		EventType:  "offline_replay",
		ReceivedAt: held.Batch.FirstAt,
	}
	if held.Batch.FlushAt.After(held.Batch.FirstAt) {
		rec.EventType = "coalesced_batch"
	}
	r.dispatchBatch(ctx, hook, held, rec, now)
	return true
}

// Handler returns an HTTP handler serving POST /webhooks/{id} and GET /healthz.
func (r *WebhookReceiver) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	})
	handleHook := func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		hookID := req.PathValue("id")
		if strings.TrimSpace(hookID) == "" {
			http.Error(w, "missing webhook id", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxWebhookBodyBytes))
		if err != nil {
			http.Error(w, "request body too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		sig := firstHeader(req.Header, "X-Hub-Signature-256", "X-Hive-Signature-256", "X-Signature-256")
		delivID := firstHeader(req.Header, "X-GitHub-Delivery", "X-Hive-Delivery", "X-Delivery-ID")
		evType := firstHeader(req.Header, "X-GitHub-Event", "X-Hive-Event", "X-Event-Type")
		headers := make(map[string]string, len(req.Header))
		for k, vals := range req.Header {
			if len(vals) > 0 {
				headers[k] = vals[0]
			}
		}
		// Senders hang up long before a turn ends, GitHub after 10 seconds.
		ctx := context.WithoutCancel(req.Context())
		rec, status, recErr := r.Receive(ctx, hookID, webhook.IncomingEvent{
			DeliveryID: delivID,
			EventType:  evType,
			Signature:  sig,
			Headers:    headers,
			Body:       body,
			ReceivedAt: r.now(),
		})
		w.Header().Set("Content-Type", "application/json")
		if recErr != nil && status == http.StatusNotFound {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "webhook not found"})
			return
		}
		if recErr != nil {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": recErr.Error()})
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":        rec.ID,
			"status":    rec.Status,
			"reason":    rec.Reason,
			"thread_id": rec.ThreadID,
		})
	}
	mux.HandleFunc("POST /webhooks/{id}", handleHook)
	mux.HandleFunc("POST /hook/{id}", handleHook)
	return mux
}

// StartLoop periodically flushes offline-held and coalesced webhook batches.
func (r *WebhookReceiver) StartLoop(ctx context.Context) {
	interval := r.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	_, _ = r.FlushDue(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = r.FlushDue(ctx)
		}
	}
}

func firstHeader(h http.Header, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(h.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

func summarizePayload(eventType string, payload map[string]any) string {
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) > 5 {
		keys = keys[:5]
	}
	if eventType == "" {
		return strings.Join(keys, ",")
	}
	if len(keys) == 0 {
		return eventType
	}
	return eventType + " (" + strings.Join(keys, ",") + ")"
}
