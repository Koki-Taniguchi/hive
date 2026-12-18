package usecase

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// No registry, store, lock manager or driver should be needed for these
// errors. The domain tests cover the individual rules and boundaries.
func TestInvalidSubmissionIsRejectedBeforeAdmission(t *testing.T) {
	s := Service{}
	c := Submit{Thread: "exists", Key: "bad key", Text: "input"}
	if _, err := s.Send(t.Context(), c, agent.Hooks{}); err == nil {
		t.Fatal("sent an invalid request")
	}
	if _, err := s.Enqueue(t.Context(), c, "owner"); err == nil {
		t.Fatal("queued an invalid request")
	}
	c.Thread, c.Project = "", "/p"
	if _, err := s.members(c, []string{"codex", "claude"}); err == nil {
		t.Fatal("compared an invalid request")
	}
}

// Changing any field of a submission must invalidate an existing receipt,
// even if the visible prompt stays the same.
func TestReceiptCoversSubmission(t *testing.T) {
	base := Submit{Key: "key", Project: "/p", Text: "a"}
	first := base.receipt()
	if first.Key != base.Key || first.Thread != base.Key || len(first.Fingerprint) != 64 || first != base.receipt() {
		t.Fatal(first)
	}
	seen := map[string]bool{first.Fingerprint: true}
	for _, change := range []func(*Submit){
		func(c *Submit) { c.Key = "id" },
		func(c *Submit) { c.Project = "/q" },
		func(c *Submit) { c.Project = ""; c.Thread = "t" },
		func(c *Submit) { c.Project = ""; c.Thread = "u" },
		func(c *Submit) { c.Text = "b" },
		func(c *Submit) { c.Model = "m" },
		func(c *Submit) { c.Provider = "claude" },
		func(c *Submit) { c.HistoryBudget = 2048 },
		func(c *Submit) { c.ForceHandoff = true },
		func(c *Submit) { c.IncludeMemory = true },
	} {
		v := base
		change(&v)
		rec := v.receipt()
		if seen[rec.Fingerprint] || v.Thread != "" && rec.Thread != v.Thread || rec.Key != v.Key {
			t.Fatal(v, rec)
		}
		seen[rec.Fingerprint] = true
	}
}
