package catalog

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func TestMoveAndUndoBoundaries(t *testing.T) {
	zero := time.Time{}
	pinned := Layout{Pinned: true}
	check := func(got Layout, err error, want Layout, wantErr error) {
		t.Helper()
		if err != wantErr || got != want {
			t.Fatalf("got %+v %v; want %+v %v", got, err, want, wantErr)
		}
	}
	for _, tc := range []struct {
		action string
		until  time.Time
		after  Position
	}{
		{"unpin", zero, Position{}},
		{"archive", zero, Position{Pinned: true, Section: Archived}},
		{"settle", zero, Position{Pinned: true, Section: Settled}},
		{"snooze", zero, Position{Pinned: true, Section: Snoozed}},
		{"snooze", now.Add(time.Hour), Position{Pinned: true, Section: Snoozed, Until: now.Add(time.Hour)}},
	} {
		s, err := pinned.Move(tc.action, tc.until, now, false)
		check(s, err, Layout{Position: tc.after, Previous: pinned.Position, UndoUntil: now.Add(5 * time.Second)}, nil)
		again, err := s.Move(tc.action, tc.until, now.Add(time.Second), false)
		check(again, err, s, nil)
		for _, d := range []time.Duration{0, time.Nanosecond, 5*time.Second - time.Nanosecond} {
			back, err := s.Move("undo-state", zero, now.Add(d), false)
			check(back, err, pinned, nil)
		}
		for _, d := range []time.Duration{-time.Nanosecond, 5 * time.Second, 6 * time.Second} {
			back, err := s.Move("undo-state", zero, now.Add(d), false)
			check(back, err, s, ErrUndo)
		}
		var live error
		if s.Section == Archived {
			live = ErrInUse
		}
		if _, err := s.Move("restore", zero, now, true); err != live {
			t.Fatal(s, err)
		}
		restored, err := s.Move("restore", zero, now, false)
		check(restored, err, Layout{Pinned: tc.after.Pinned}, nil)
	}
	v, err := Layout{}.Move("pin", zero, now, true)
	check(v, err, pinned, nil)
	for _, a := range []string{"archive", "settle"} {
		v, err := pinned.Move(a, zero, now, true)
		check(v, err, pinned, ErrInUse)
	}
	for _, when := range []time.Time{now, now.Add(-time.Second)} {
		v, err := pinned.Move("snooze", when, now, false)
		check(v, err, pinned, ErrTime)
	}
	s, err := pinned.Move("snooze", now.Add(time.Second), now, true)
	if err != nil || s.At(now) != s.Position || s.At(now.Add(time.Second)) != pinned.Position || s.At(now.Add(2*time.Second)) != pinned.Position {
		t.Fatal(s, err)
	}
	v, err = s.Move("settle", zero, now, false)
	if err != nil || v.Section != Settled || !v.Until.IsZero() {
		t.Fatal(v, err)
	}
	archived := Layout{Section: Archived}
	old := Position{Section: Archived, Until: now.Add(-time.Hour)}
	if old.At(now) != old {
		t.Fatal("an old snooze deadline must not wake an archive")
	}
	v, err = archived.Move("pin", zero, now, false)
	check(v, err, archived, ErrArchived)
	v, err = pinned.Move("other", zero, now, false)
	check(v, err, pinned, ErrAction)
}

func TestSnoozeDeadlines(t *testing.T) {
	for input, want := range map[string]time.Time{"forever": {}, "1ns": now.Add(1), "90m": now.Add(90 * time.Minute), "2026-12-01T22:00:00+09:00": now.Add(time.Hour)} {
		if got, err := Deadline(input, now); err != nil || got != want {
			t.Fatal(input, got, err)
		}
	}
	for _, input := range []string{"", "for", "0s", "-1s", "2026-12-01T12:00:00Z", "2026-12-01T11:59:59Z"} {
		if _, err := Deadline(input, now); !errors.Is(err, ErrTime) {
			t.Fatal(input, err)
		}
	}
	var detail *time.ParseError
	if _, err := Deadline("2026-12-01T27:00:00Z", now); !errors.As(err, &detail) || detail.Value != "2026-12-01T27:00:00Z" {
		t.Fatal("missing RFC3339 parse failure", err)
	}
}

func TestReversibleMoveProperty(t *testing.T) {
	prop := func(pinned bool, i uint8, n uint32) bool {
		action := []string{"archive", "settle", "snooze", "unpin"}[i%4]
		if action == "unpin" {
			pinned = true
		}
		start := Layout{Pinned: pinned}
		moved, err := start.Move(action, time.Time{}, now, false)
		if err != nil || moved == start {
			return false
		}
		back, err := moved.Move("undo-state", time.Time{}, now.Add(time.Duration(n)), false)
		return err == nil && back == start
	}
	testprop.Config{Cases: 500, Seed: 32}.Check(t, prop)
}

func TestLocalTitle(t *testing.T) {
	for in, want := range map[string]string{
		"a b": "a b",
		"  新規 \t  会話\n  \u202eを\x00調査   ":             "新規 会話 を 調査",
		"[#Image1:/t/my\\ a.png][#Image2:/b.jpg] fix": "[#Image1][#Image2] fix",
		"[#Image1:/$(x).png]":                         "[#Image1:/$(x).png]",
		"\x00\t":                                      "", "x": "x", strings.Repeat("蜂", 72): strings.Repeat("蜂", 72),
		strings.Repeat("蜂", 73):           strings.Repeat("蜂", 71) + "…",
		strings.Repeat("y", 70) + "   xx": strings.Repeat("y", 70) + "…",
	} {
		if got := Title(in); got != want {
			t.Fatalf("%q => %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "  ", "a\x1b", "a\u202e", "a\xff", strings.Repeat("あ", 121)} {
		if ValidateTitle(bad) == nil {
			t.Fatal(bad)
		}
	}
	if err := ValidateTitle(strings.Repeat("あ", 120)); err != nil {
		t.Fatal(err)
	}
}
