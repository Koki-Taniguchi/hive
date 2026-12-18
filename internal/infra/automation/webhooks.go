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
)

type webhookSecretsDocument struct {
	Version int               `json:"version"`
	Secrets map[string]string `json:"secrets"`
}

// OfflineBatch is a verified webhook batch held on disk while the dispatcher
// is unavailable and replayed once the server comes back online (CFG-10).
type OfflineBatch struct {
	ID       string               `json:"id"`
	HookID   string               `json:"hook_id"`
	Batch    webhook.PendingBatch `json:"batch"`
	QueuedAt time.Time            `json:"queued_at"`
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

func (s WebhookStore) saveRuntimeState(ctx context.Context, dedup []webhook.DedupEntry, pending []webhook.PendingBatch, offline []OfflineBatch) error {
	return s.store.Locked(ctx, webhooksFile, func(d private.Document) error {
		var doc webhookDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		doc.Dedup = dedup
		doc.PendingBatches = pending
		doc.OfflineQueue = offline
		return d.Write(doc)
	})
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
	for i := len(doc.Deliveries) - 1; i >= 0; i-- {
		rec := doc.Deliveries[i]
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

	mu        sync.Mutex
	loaded    bool
	dedup     webhook.Deduplicator
	limiter   webhook.RateLimiter
	coalescer webhook.Coalescer
	offline   []OfflineBatch
}

func (r *WebhookReceiver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now().UTC()
}

func (r *WebhookReceiver) ensureLoadedLocked() {
	if r.loaded {
		return
	}
	r.loaded = true
	doc, err := r.Store.readDoc()
	if err != nil {
		return
	}
	r.dedup.Import(doc.Dedup)
	r.coalescer.Restore(doc.PendingBatches)
	r.offline = slices.Clone(doc.OfflineQueue)
}

func (r *WebhookReceiver) persistLocked(ctx context.Context, now time.Time) {
	r.dedup.Prune(now)
	r.limiter.Prune(now)
	_ = r.Store.saveRuntimeState(ctx, r.dedup.Export(), r.coalescer.Pending(), r.offline)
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
	r.ensureLoadedLocked()
	if !r.limiter.Allow(hook.ID, hook.RateLimitPerMin, now) {
		r.mu.Unlock()
		rec.Status = webhook.StatusRateLimited
		rec.Reason = "rate limit exceeded"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusTooManyRequests, nil
	}
	r.mu.Unlock()

	if !webhook.VerifySignature(hook.Secret, ev.Body, ev.Signature) {
		rec.Status = webhook.StatusInvalidSignature
		rec.Reason = "HMAC-SHA256 signature verification failed"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusUnauthorized, nil
	}

	r.mu.Lock()
	if r.dedup.Seen(hook.ID, ev.DeliveryID, ev.Body, now) {
		r.mu.Unlock()
		rec.Status = webhook.StatusDuplicate
		rec.Reason = "duplicate delivery within 7d window"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusOK, nil
	}
	r.mu.Unlock()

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

	if !webhook.MatchFilters(hook.Filters, ev.EventType, payload) {
		r.mu.Lock()
		r.persistLocked(ctx, now)
		r.mu.Unlock()
		rec.Status = webhook.StatusFiltered
		rec.Reason = "did not match filter rules"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec, http.StatusOK, nil
	}

	item := webhook.BatchItem{
		DeliveryID: ev.DeliveryID,
		EventType:  ev.EventType,
		Payload:    payload,
		ReceivedAt: now,
	}

	r.mu.Lock()
	ready, queued := r.coalescer.Add(hook, item, now)
	r.persistLocked(ctx, now)
	r.mu.Unlock()

	if ready != nil {
		dispatchedRec := r.dispatchBatch(ctx, hook, *ready, rec, now)
		if !queued {
			return dispatchedRec, http.StatusAccepted, nil
		}
	}

	rec.Status = webhook.StatusCoalesced
	rec.Reason = fmt.Sprintf("coalescing for %ds", hook.CoalesceSeconds)
	_ = r.Store.AppendDelivery(ctx, rec)
	return rec, http.StatusAccepted, nil
}

func (r *WebhookReceiver) dispatchBatch(ctx context.Context, hook webhook.Hook, batch webhook.PendingBatch, rec webhook.DeliveryRecord, now time.Time) webhook.DeliveryRecord {
	if r.Dispatch == nil {
		r.holdOffline(ctx, hook.ID, batch, now)
		rec.Status = webhook.StatusQueued
		rec.Reason = "held offline until server is available"
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec
	}
	prompt := webhook.RenderBatchPrompt(hook.PromptTemplate, batch.Events)
	threadID := ""
	if hook.TargetKind == webhook.TargetReuseThread || hook.TargetKind == webhook.TargetFreshSession {
		threadID = hook.ThreadID
	}
	res, err := r.Dispatch.Dispatch(ctx, DispatchRequest{
		ThreadID:     threadID,
		FreshSession: hook.TargetKind == webhook.TargetFreshSession,
		Project:      hook.Project,
		Prompt:       prompt,
		Provider:     hook.Provider,
		Model:        hook.Model,
		Effort:       hook.Effort,
		Mode:         hook.Mode,
		Key:          newID("whrun"),
	})
	if err != nil {
		rec.Status = webhook.StatusFailed
		rec.Reason = err.Error()
		_ = r.Store.AppendDelivery(ctx, rec)
		return rec
	}
	if res.ThreadID != "" {
		_ = r.Store.BindThread(ctx, hook.ID, res.ThreadID, now)
	}
	rec.Status = webhook.StatusDispatched
	rec.ThreadID = res.ThreadID
	rec.DispatchedAt = now
	_ = r.Store.AppendDelivery(ctx, rec)
	return rec
}

func (r *WebhookReceiver) holdOffline(ctx context.Context, hookID string, batch webhook.PendingBatch, now time.Time) {
	r.mu.Lock()
	r.ensureLoadedLocked()
	r.offline = append(r.offline, OfflineBatch{
		ID:       newID("off"),
		HookID:   hookID,
		Batch:    batch,
		QueuedAt: now,
	})
	r.persistLocked(ctx, now)
	r.mu.Unlock()
}

// FlushDue drains offline-held batches and any coalesced batches whose window
// has closed, dispatching each to its configured thread.
func (r *WebhookReceiver) FlushDue(ctx context.Context) (int, error) {
	now := r.now()
	r.mu.Lock()
	r.ensureLoadedLocked()
	offline := slices.Clone(r.offline)
	r.offline = nil
	due := r.coalescer.FlushDue(now)
	r.persistLocked(ctx, now)
	r.mu.Unlock()

	dispatched := 0
	var remaining []OfflineBatch
	for _, ob := range offline {
		hook, ok, err := r.Store.GetHook(ob.HookID)
		if err != nil || !ok || !hook.Enabled {
			continue
		}
		if r.Dispatch == nil {
			remaining = append(remaining, ob)
			continue
		}
		rec := webhook.DeliveryRecord{
			ID:         newID("dlv"),
			HookID:     hook.ID,
			EventType:  "offline_replay",
			ReceivedAt: ob.QueuedAt,
		}
		r.dispatchBatch(ctx, hook, ob.Batch, rec, now)
		dispatched++
	}
	if len(remaining) > 0 {
		r.mu.Lock()
		r.offline = append(remaining, r.offline...)
		r.persistLocked(ctx, now)
		r.mu.Unlock()
	}

	for _, b := range due {
		hook, ok, err := r.Store.GetHook(b.HookID)
		if err != nil || !ok || !hook.Enabled {
			continue
		}
		rec := webhook.DeliveryRecord{
			ID:         newID("dlv"),
			HookID:     hook.ID,
			EventType:  "coalesced_batch",
			ReceivedAt: b.FirstAt,
		}
		r.dispatchBatch(ctx, hook, b, rec, now)
		dispatched++
	}
	return dispatched, nil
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
		rec, status, recErr := r.Receive(req.Context(), hookID, webhook.IncomingEvent{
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
