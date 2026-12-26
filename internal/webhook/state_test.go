package webhook

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func TestPruneKeepsTheLatestDeliveries(t *testing.T) {
	var d Deduplicator
	t0 := time.Unix(1000, 0)
	for i := range MaxDedupEntries + 2 {
		d.Seen("h", strconv.Itoa(i), nil, t0.Add(time.Duration(i)))
	}
	d.Prune(t0.Add(time.Hour))
	if n := len(d.Export()); n != MaxDedupEntries {
		t.Fatal(n)
	}
	for id, want := range map[string]bool{"1": false, "2": true, strconv.Itoa(MaxDedupEntries + 1): true} {
		if got := d.Seen("h", id, nil, t0.Add(time.Hour)); got != want {
			t.Errorf("delivery %s: %t", id, got)
		}
	}
}

func TestDeduplicator(t *testing.T) {
	var d Deduplicator
	d.Prune(t0)
	if len(d.Export()) != 0 {
		t.Fatal("zero value is not empty")
	}
	if d.Seen("h", "id1", []byte("a"), t0) {
		t.Fatal("first delivery")
	}
	var zero Deduplicator
	if zero.Seen("h", "id", nil, time.Time{}) {
		t.Error("first delivery at the zero time")
	}
	if !d.Seen("h", "id1", []byte("other body"), t0.Add(DedupWindow-time.Nanosecond)) {
		t.Error("retry inside the window")
	}
	if d.Seen("h2", "id1", []byte("a"), t0) || d.Seen("h", "id2", []byte("a"), t0) {
		t.Error("the key must include hook and delivery")
	}
	// Without an ID the body hash identifies the delivery.
	if d.Seen("h", "", []byte("body"), t0) || !d.Seen("h", "", []byte("body"), t0.Add(time.Hour)) || d.Seen("h", "", []byte("body2"), t0) {
		t.Error("body hash")
	}
	// A repeat does not extend the window from the first arrival.
	if d.Seen("h", "id1", nil, t0.Add(DedupWindow)) {
		t.Error("window must expire")
	}
	exported := d.Export()
	keys := make([]string, len(exported))
	for i, e := range exported {
		keys[i] = e.Key
	}
	if len(keys) != 5 || !slices.IsSorted(keys) || !slices.Contains(keys, "h\x00id:id1") ||
		!slices.Contains(keys, "h\x00sha256:230d8358dc8e8890b4c58deeb62912ee2f20357ae92a5cc861b98e68fe31acb5") {
		t.Fatal(keys)
	}

	var restored Deduplicator
	restored.Import(exported)
	if !slices.Equal(restored.Export(), exported) || !restored.Seen("h", "id1", nil, t0.Add(DedupWindow)) {
		t.Fatal("import must restore every entry")
	}
	restored.Import(nil)
	if len(restored.Export()) != 0 {
		t.Error("import replaces the state")
	}

	d.Prune(t0.Add(DedupWindow))
	if got := d.Export(); len(got) != 1 || got[0].Key != "h\x00id:id1" || !got[0].SeenAt.Equal(t0.Add(DedupWindow)) {
		t.Error("prune must keep entries younger than the window", got)
	}
	d.Prune(t0.Add(2*DedupWindow - time.Nanosecond))
	if len(d.Export()) != 1 {
		t.Error("pruned too early")
	}
}

func TestRateLimiter(t *testing.T) {
	var r RateLimiter
	r.Prune(t0)
	for i := range 3 {
		if !r.Allow("h", 3, t0.Add(time.Duration(i)*time.Second)) {
			t.Fatal(i)
		}
	}
	if r.Allow("h", 3, t0.Add(59*time.Second)) {
		t.Error("fourth request in a minute")
	}
	if !r.Allow("other", 3, t0) {
		t.Error("limits are per hook")
	}
	// A rejected request does not count against the window.
	if !r.Allow("h", 3, t0.Add(time.Minute)) || r.Allow("h", 3, t0.Add(time.Minute)) {
		t.Error("sliding window")
	}
	for i := range DefaultRateLimitPerMin {
		if !r.Allow("default", 0, t0) {
			t.Fatal(i)
		}
	}
	if r.Allow("default", 0, t0) || r.Allow("default", -1, t0) {
		t.Error("zero limit means 60 per minute")
	}
	if !r.Allow("one", 1, t0) || r.Allow("one", 1, t0.Add(59*time.Second)) {
		t.Error("a limit of one")
	}
	r.Prune(t0.Add(30 * time.Second))
	if r.Allow("one", 1, t0.Add(30*time.Second)) {
		t.Error("prune dropped the only recent request")
	}
	r.Prune(t0.Add(time.Minute + time.Second))
	if _, ok := r.hits["default"]; ok || len(r.hits["h"]) != 2 {
		t.Error("prune", r.hits)
	}
	r.Prune(t0.Add(time.Hour))
	if len(r.hits) != 0 {
		t.Error("prune must drop idle hooks", r.hits)
	}
}

func TestCoalescer(t *testing.T) {
	item := func(id string) BatchItem { return BatchItem{DeliveryID: id, EventType: "push"} }
	ids := func(b PendingBatch) []string {
		var out []string
		for _, e := range b.Events {
			out = append(out, e.DeliveryID)
		}
		return out
	}
	var c Coalescer
	if got := c.FlushDue(t0); got != nil || len(c.Pending()) != 0 {
		t.Fatal("zero value", got)
	}

	ready, queued := c.Add(Hook{ID: "now"}, item("n1"), t0)
	if queued || ready == nil || ready.HookID != "now" || !slices.Equal(ids(*ready), []string{"n1"}) || !ready.FirstAt.Equal(t0) || !ready.FlushAt.Equal(t0) {
		t.Fatal("without a window", ready, queued)
	}
	if len(c.Pending()) != 0 {
		t.Fatal("an immediate delivery must not wait")
	}

	hook := Hook{ID: "a", CoalesceSeconds: 10}
	for i, id := range []string{"a1", "a2"} {
		if ready, queued := c.Add(hook, item(id), t0.Add(time.Duration(i)*9*time.Second)); ready != nil || !queued {
			t.Fatal(id, ready, queued)
		}
	}
	c.Add(Hook{ID: "b", CoalesceSeconds: 5}, item("b1"), t0.Add(5*time.Second))
	pending := c.Pending()
	if len(pending) != 2 || pending[0].HookID != "a" || pending[1].HookID != "b" ||
		!pending[0].FirstAt.Equal(t0) || !pending[0].FlushAt.Equal(t0.Add(10*time.Second)) || !slices.Equal(ids(pending[0]), []string{"a1", "a2"}) {
		t.Fatal("pending", pending)
	}
	pending[0].Events[0].DeliveryID = "changed"
	if c.Pending()[0].Events[0].DeliveryID != "a1" {
		t.Error("pending must return copies")
	}

	if due := c.FlushDue(t0.Add(10*time.Second - time.Nanosecond)); len(due) != 0 {
		t.Error("flushed early", due)
	}
	due := c.FlushDue(t0.Add(10 * time.Second))
	if len(due) != 2 || due[0].HookID != "a" || due[1].HookID != "b" || len(c.Pending()) != 0 {
		t.Fatal("flush", due)
	}

	// After a missed flush, the closed batch is ready and the item starts a new one.
	c.Add(hook, item("a3"), t0)
	ready, queued = c.Add(hook, item("a4"), t0.Add(time.Hour))
	if !queued || ready == nil || !slices.Equal(ids(*ready), []string{"a3"}) {
		t.Fatal("late add", ready, queued)
	}
	if p := c.Pending(); len(p) != 1 || !slices.Equal(ids(p[0]), []string{"a4"}) || !p[0].FirstAt.Equal(t0.Add(time.Hour)) || !p[0].FlushAt.Equal(t0.Add(time.Hour+10*time.Second)) {
		t.Fatal("new batch", p)
	}

	saved := c.Pending()
	var restored Coalescer
	restored.Restore(saved)
	saved[0].Events[0].DeliveryID = "changed"
	if p := restored.Pending(); len(p) != 1 || !slices.Equal(ids(p[0]), []string{"a4"}) {
		t.Fatal("restore", p)
	}
	restored.Add(hook, item("a5"), t0.Add(time.Hour))
	if p := restored.Pending(); !slices.Equal(ids(p[0]), []string{"a4", "a5"}) {
		t.Fatal("restored batch keeps collecting", p)
	}
	restored.Restore(nil)
	if len(restored.Pending()) != 0 {
		t.Error("restore replaces the state")
	}
}

func TestBatchOrder(t *testing.T) {
	// Flush time first, then hook ID, whatever the map order.
	var batches []PendingBatch
	for i, id := range []string{"h", "g", "f", "e", "d", "c", "b", "a"} {
		batches = append(batches, PendingBatch{HookID: id, FlushAt: t0.Add(time.Duration(i/4) * time.Second)})
	}
	want := []string{"e", "f", "g", "h", "a", "b", "c", "d"}
	hooks := func(bs []PendingBatch) []string {
		var out []string
		for _, b := range bs {
			out = append(out, b.HookID)
		}
		return out
	}
	for range 20 {
		var c Coalescer
		c.Restore(batches)
		if got := hooks(c.Pending()); !slices.Equal(got, want) {
			t.Fatal("pending", got)
		}
		if got := hooks(c.FlushDue(t0.Add(time.Second))); !slices.Equal(got, want) {
			t.Fatal("flush", got)
		}
	}
}
