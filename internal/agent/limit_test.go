package agent

import (
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestStopLimitMessages(t *testing.T) {
	for typ, suffix := range map[LimitKind]string{UsageLimit: "", SpendLimit: " (spend limit)", RateLimit: " (rate limit)", SessionBudget: " (session budget)", "unknown": ""} {
		if got := (&StopLimit{Kind: typ}).Error(); got != "usage limit reached"+suffix {
			t.Fatal(typ, got)
		}
	}
}

func TestLatestKnownResetProperty(t *testing.T) {
	at := time.Unix(30, 0)
	for _, stop := range []*StopLimit{nil, {}, {Windows: []LimitWindow{{ResetsAt: &at}, {}}}, {Windows: []LimitWindow{{ResetsAt: &time.Time{}}}}} {
		if got, known := stop.Reset(); known || !got.IsZero() {
			t.Fatal(stop, got)
		}
	}
	testprop.Config{Cases: 1500}.Check(t, func(v []uint32) bool {
		var l StopLimit
		var end uint32
		for _, n := range v {
			x := time.Unix(int64(n), 0)
			l.Windows = append(l.Windows, LimitWindow{ResetsAt: &x})
			end = max(end, n)
		}
		got, ok := l.Reset()
		return ok == (len(v) > 0) && (!ok || got.Unix() == int64(end) && got.Location() == time.UTC)
	})
}
