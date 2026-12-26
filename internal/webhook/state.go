package webhook

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"
)

// The types below are not safe for concurrent use. The server already
// serializes each change with its persistence.

// DedupEntry is the persisted form of one remembered delivery.
type DedupEntry struct {
	Key    string
	SeenAt time.Time
}

// Deduplicator remembers deliveries for DedupWindow from their first arrival.
// The zero value is ready to use.
type Deduplicator struct {
	seen map[string]time.Time
}

// A delivery without an ID is identified by the hash of its body.
func dedupKey(hookID, deliveryID string, body []byte) string {
	if deliveryID != "" {
		return hookID + "\x00id:" + deliveryID
	}
	sum := sha256.Sum256(body)
	return hookID + "\x00sha256:" + hex.EncodeToString(sum[:])
}

// Seen reports a repeat within DedupWindow and records a new delivery.
func (d *Deduplicator) Seen(hookID, deliveryID string, body []byte, now time.Time) bool {
	key := dedupKey(hookID, deliveryID, body)
	if at, ok := d.seen[key]; ok && now.Sub(at) < DedupWindow {
		return true
	}
	if d.seen == nil {
		d.seen = map[string]time.Time{}
	}
	d.seen[key] = now
	return false
}

// Prune forgets old deliveries, and the oldest ones above MaxDedupEntries.
func (d *Deduplicator) Prune(now time.Time) {
	maps.DeleteFunc(d.seen, func(_ string, at time.Time) bool { return now.Sub(at) >= DedupWindow })
	if extra := len(d.seen) - MaxDedupEntries; extra > 0 {
		for _, key := range slices.SortedFunc(maps.Keys(d.seen), func(a, b string) int { return d.seen[a].Compare(d.seen[b]) })[:extra] {
			delete(d.seen, key)
		}
	}
}

// Export lists the remembered deliveries sorted by key.
func (d *Deduplicator) Export() []DedupEntry {
	out := make([]DedupEntry, 0, len(d.seen))
	for key, at := range d.seen {
		out = append(out, DedupEntry{Key: key, SeenAt: at})
	}
	slices.SortFunc(out, func(a, b DedupEntry) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// Import replaces the remembered deliveries.
func (d *Deduplicator) Import(entries []DedupEntry) {
	d.seen = make(map[string]time.Time, len(entries))
	for _, e := range entries {
		d.seen[e.Key] = e.SeenAt
	}
}

// RateLimiter counts accepted requests per hook over a sliding minute.
// The zero value is ready to use.
type RateLimiter struct {
	hits map[string][]time.Time
}

// Allow records an accepted request. A limit of zero or less means
// DefaultRateLimitPerMin.
func (r *RateLimiter) Allow(hookID string, limit int, now time.Time) bool {
	if limit <= 0 {
		limit = DefaultRateLimitPerMin
	}
	if r.hits == nil {
		r.hits = map[string][]time.Time{}
	}
	recent := lastMinute(r.hits[hookID], now)
	allowed := len(recent) < limit
	if allowed {
		recent = append(recent, now)
	}
	r.hits[hookID] = recent
	return allowed
}

func (r *RateLimiter) Prune(now time.Time) {
	for id, hits := range r.hits {
		if recent := lastMinute(hits, now); len(recent) > 0 {
			r.hits[id] = recent
		} else {
			delete(r.hits, id)
		}
	}
}

func lastMinute(hits []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(hits, func(at time.Time) bool { return now.Sub(at) >= time.Minute })
}

// BatchItem is one verified delivery waiting in a batch.
type BatchItem struct {
	DeliveryID string
	EventType  string
	Payload    map[string]any
	ReceivedAt time.Time
}

// PendingBatch collects the deliveries of one hook until FlushAt.
type PendingBatch struct {
	HookID  string
	Events  []BatchItem
	FirstAt time.Time
	FlushAt time.Time
}

// Coalescer keeps at most one open batch per hook. The window starts at the
// first delivery and does not move. The zero value is ready to use.
type Coalescer struct {
	pending map[string]PendingBatch
}

// Add returns a batch to dispatch now, if any, and whether item waits in an
// open batch. Without a coalesce window the item is dispatched alone. A batch
// whose window already closed is returned, and item opens the next batch.
func (c *Coalescer) Add(hook Hook, item BatchItem, now time.Time) (ready *PendingBatch, queued bool) {
	if hook.CoalesceSeconds == 0 {
		return &PendingBatch{HookID: hook.ID, Events: []BatchItem{item}, FirstAt: now, FlushAt: now}, false
	}
	if c.pending == nil {
		c.pending = map[string]PendingBatch{}
	}
	open, ok := c.pending[hook.ID]
	if ok && !now.Before(open.FlushAt) {
		ready, ok = &open, false
	}
	next := PendingBatch{
		HookID:  hook.ID,
		Events:  []BatchItem{item},
		FirstAt: now,
		FlushAt: now.Add(time.Duration(hook.CoalesceSeconds) * time.Second),
	}
	if ok {
		next = open
		next.Events = append(next.Events, item)
	}
	c.pending[hook.ID] = next
	return ready, true
}

// FlushDue removes and returns the batches whose window has closed.
func (c *Coalescer) FlushDue(now time.Time) []PendingBatch {
	var due []PendingBatch
	for id, b := range c.pending {
		if !now.Before(b.FlushAt) {
			due = append(due, b)
			delete(c.pending, id)
		}
	}
	sortBatches(due)
	return due
}

// Pending returns copies of the open batches for persistence.
func (c *Coalescer) Pending() []PendingBatch {
	out := make([]PendingBatch, 0, len(c.pending))
	for _, b := range c.pending {
		b.Events = slices.Clone(b.Events)
		out = append(out, b)
	}
	sortBatches(out)
	return out
}

// Restore replaces the open batches, for example after a restart.
func (c *Coalescer) Restore(batches []PendingBatch) {
	c.pending = make(map[string]PendingBatch, len(batches))
	for _, b := range batches {
		b.Events = slices.Clone(b.Events)
		c.pending[b.HookID] = b
	}
}

func sortBatches(batches []PendingBatch) {
	slices.SortFunc(batches, func(a, b PendingBatch) int {
		if n := a.FlushAt.Compare(b.FlushAt); n != 0 {
			return n
		}
		return strings.Compare(a.HookID, b.HookID)
	})
}
