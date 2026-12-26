package journal

import (
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestRepeatedQuotaReadingIsNotStored(t *testing.T) {
	start := time.Date(2026, 12, 25, 9, 0, 0, 123, time.Local)
	reading := func(after time.Duration, used float64) domain.QuotaSnapshot {
		reset := start.Add(time.Hour)
		return domain.QuotaSnapshot{Provider: "codex", Profile: "p", At: start.Add(after),
			Value: agent.Allowance{Windows: []agent.Quota{{Name: "week", UsedPercent: used, ResetsAt: &reset}}, Allowed: new(true)}}
	}
	pause := func(after time.Duration, profile string) domain.QuotaSnapshot {
		return domain.QuotaSnapshot{Provider: "codex", Profile: profile, At: start.Add(after),
			Pause: domain.QuotaPause{Kind: agent.UsageLimit, Until: start.Add(time.Hour)}}
	}
	for _, tc := range []struct {
		name    string
		between *domain.QuotaSnapshot
		turn    time.Duration // when a turn of the profile ended
		next    domain.QuotaSnapshot
		stored  bool
	}{
		{name: "same", next: reading(59*time.Second, 10)},
		{name: "a minute later", next: reading(time.Minute, 10), stored: true},
		{name: "changed", next: reading(time.Second, 11), stored: true},
		// A newer positive reading must reopen a target that was paused meanwhile.
		{name: "after a pause", between: new(pause(time.Second, "p")), next: reading(2*time.Second, 10), stored: true},
		{name: "after a pause of another account", between: new(pause(time.Second, "q")), next: reading(2*time.Second, 10)},
		{name: "after a turn", turn: time.Second, next: reading(2*time.Second, 10), stored: true},
		{name: "older turn", turn: -time.Second, next: reading(2*time.Second, 10)},
		{name: "first pause", next: pause(time.Second, "p"), stored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			ctx := t.Context()
			save := func(db *DB, x domain.QuotaSnapshot) {
				t.Helper()
				if err := db.RunWritable(ctx, func(w tx.WritableTx) error { return db.SaveQuota(ctx, w, x) }); err != nil {
					t.Fatal(err)
				}
			}
			first := openTest(t, home)
			save(first, reading(0, 10))
			if tc.between != nil {
				save(first, *tc.between)
			}
			if tc.turn != 0 {
				if err := first.RunWritable(ctx, func(w tx.WritableTx) error {
					return first.SaveTurn(ctx, w, domain.Turn{Key: "t", At: policy.Anchor{Thread: "t", Target: policy.Target{Provider: "codex", Profile: "p"}}, Status: domain.Completed, Ended: start.Add(tc.turn)})
				}); err != nil {
					t.Fatal(err)
				}
			}
			db := openTest(t, home) // compare with the values read from disk
			if err := db.RunReadOnly(ctx, func(tx.ReadOnlyTx) error { return nil }); err != nil {
				t.Fatal(err)
			}
			before := db.sequence
			save(db, tc.next)
			if stored := db.sequence != before; stored != tc.stored {
				t.Fatalf("stored = %v, want %v", stored, tc.stored)
			}
		})
	}
}
