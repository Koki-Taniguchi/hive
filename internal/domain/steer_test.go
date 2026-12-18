package domain

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestSteerSnapshotsOwnTheirRecords(t *testing.T) {
	first := Steer{Key: "one", Text: "same", Delivery: agent.Accepted}
	guard := Steer{Key: "guard"}
	backing := []Steer{first, guard}
	turn := Turn{Key: "root", Status: Running, Steers: backing[:1]}
	at := time.Date(2026, 12, 1, 17, 28, 34, 12, time.FixedZone("JST", 9*3600))
	r, prior, err := turn.ReserveSteer("two", "same", at)
	if err != nil || prior != "" {
		t.Fatal(prior, err)
	}
	before := r.Pending()
	after, status := r.Resolve(agent.Rejected)
	want := Steer{Key: "two", Text: "same", At: at.UTC(), Delivery: agent.Pending}
	if before.Key != turn.Key || before.Status != Running || !slices.Equal(before.Steers, []Steer{first, want}) {
		t.Fatal(before)
	}
	before.Steers[0].Text = "changed"
	before.Steers[1].Text = "changed too"
	want.Delivery = agent.Rejected
	if status != agent.Rejected || after.Key != turn.Key || after.Status != Running ||
		!slices.Equal(after.Steers, []Steer{first, want}) {
		t.Fatal(after, status)
	}
	after.Steers[0].Text = "another change"
	if !slices.Equal(backing, []Steer{first, guard}) {
		t.Fatal(backing)
	}
}

func TestSteerAdmissionRequiresActiveTurnAndValidInput(t *testing.T) {
	for _, status := range []Status{Completed, Interrupted, Failed, ""} {
		if _, old, err := (Turn{Status: status}).ReserveSteer("one", "more", time.Time{}); err != ErrStale || old != "" {
			t.Fatal(status, old, err)
		}
	}
	turn := Turn{Status: Running}
	for _, tc := range [][2]string{{"bad key", "text"}, {"", "text"}, {"k", "　"}, {"k", "\xff"}} {
		if _, old, err := turn.ReserveSteer(tc[0], tc[1], time.Time{}); err == nil || old != "" {
			t.Fatal(tc, old, err)
		}
	}
}

func TestSteerDeliveryOnRetry(t *testing.T) {
	for _, tc := range []struct{ reply, want agent.Delivery }{
		{agent.Accepted, agent.Accepted}, {agent.Queued, agent.Queued}, {agent.Rejected, agent.Rejected},
		{agent.Pending, agent.Unknown}, {agent.Unknown, agent.Unknown}, {"", agent.Unknown}, {"other", agent.Unknown},
	} {
		t.Run(string(tc.reply), func(t *testing.T) {
			turn := Turn{Status: Running}
			r, _, err := turn.ReserveSteer("id", "text", time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			saved, got := r.Resolve(tc.reply)
			if got != tc.want || len(saved.Steers) != 1 || saved.Steers[0].Delivery != tc.want {
				t.Fatal(got, saved)
			}
			// Older records may contain unnormalized replies.
			saved.Steers[0].Delivery = tc.reply
			want := tc.want
			if tc.reply == agent.Pending {
				want = agent.Pending
			}
			if _, got, err := saved.ReserveSteer("id", "text", time.Time{}); got != want || err != nil {
				t.Fatal(got, err)
			}
			saved.Status = Interrupted
			if got, err := saved.SteerDelivery("id", "text"); got != tc.want || err != nil {
				t.Fatal(got, err)
			}
			if got, err := saved.SteerDelivery("id", "changed"); got != "" || err != ErrConflict {
				t.Fatal(got, err)
			}
		})
	}
}

func TestSteerCountAllowsReplayAtCapacity(t *testing.T) {
	turn := Turn{Status: Running}
	for i := range 32 {
		r, old, err := turn.ReserveSteer(strconv.Itoa(i), "x", time.Time{})
		if err != nil || old != "" {
			t.Fatal(i, old, err)
		}
		turn, _ = r.Resolve(agent.Accepted)
	}
	if _, old, err := turn.ReserveSteer("32", "x", time.Time{}); err != ErrSteerLimit || old != "" {
		t.Fatal(old, err)
	}
	if _, old, err := turn.ReserveSteer("31", "x", time.Time{}); err != nil || old != agent.Accepted {
		t.Fatal(old, err)
	}
	if _, old, err := turn.ReserveSteer("0", "y", time.Time{}); err != ErrConflict || old != "" {
		t.Fatal(old, err)
	}
}

func TestSteerByteLimitCountsAllAttempts(t *testing.T) {
	turn := Turn{Status: Running}
	part := strings.Repeat("界", 32768)
	for i, d := range []agent.Delivery{agent.Rejected, agent.Unknown, agent.Pending, agent.Queued, agent.Accepted} {
		turn.Steers = append(turn.Steers, Steer{Key: strconv.Itoa(i), Text: part, Delivery: d})
	}
	// 15 * 32 KiB already used, regardless of the delivery outcomes.
	for _, tc := range []struct {
		add  int
		want error
	}{{32767, nil}, {32768, nil}, {32769, ErrSteerLimit}} {
		_, old, err := turn.ReserveSteer("next", strings.Repeat("a", tc.add), time.Time{})
		if old != "" || err != tc.want {
			t.Fatal(tc.add, old, err)
		}
	}
}

func TestSteeringDispatchesEachIDAtMostOnceProperty(t *testing.T) {
	type entry struct {
		text   string
		result agent.Delivery
	}
	property := func(events []uint8) bool {
		turn := Turn{Status: Running}
		log := make(map[string]entry)
		for _, e := range events {
			key, text := strconv.Itoa(int(e%16)), []string{"a", "b"}[e>>4&1]
			r, prior, err := turn.ReserveSteer(key, text, time.Time{})
			if first, ok := log[key]; ok {
				if first.text != text {
					if err != ErrConflict || prior != "" {
						return false
					}
				} else if err != nil || prior != first.result {
					return false
				}
				continue
			}
			if err != nil || prior != "" {
				return false
			}
			reply := []agent.Delivery{agent.Accepted, agent.Queued, agent.Rejected, agent.Unknown, agent.Pending, "", "bad", "other"}[e>>5]
			turn, _ = r.Resolve(reply)
			if e>>5 >= 3 {
				reply = agent.Unknown
			}
			log[key] = entry{text, reply}
		}
		if len(turn.Steers) != len(log) {
			return false
		}
		for key, first := range log {
			if got, err := turn.SteerDelivery(key, first.text); err != nil || got != first.result {
				return false
			}
		}
		return true
	}
	testprop.Config{Cases: 100, Seed: 73}.Check(t, property)
}
