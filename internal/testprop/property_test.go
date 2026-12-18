package testprop

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

func TestIndependentStreams(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		seed int64
	}{
		{"", 7}, {"0", 0}, {"-1", -1}, {"9223372036854775807", 1<<63 - 1},
	} {
		cfg := Config{Cases: 12, Seed: 7}
		a, seed, err := cfg.options(tc.raw)
		if err != nil || a.MaxCount != 12 || seed != tc.seed {
			t.Fatal(tc, a, seed, err)
		}
		b, _, err := cfg.options(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		want := rand.New(rand.NewSource(tc.seed))
		for range 16 {
			v := want.Int63()
			if a.Rand.Int63() != v || b.Rand.Int63() != v {
				t.Fatal(tc)
			}
		}
	}
	for _, bad := range []string{"a", "1 2", "9223372036854775808"} {
		if _, _, err := (Config{}).options(bad); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestCaseCount(t *testing.T) {
	count := 0
	Config{Cases: 17}.Check(t, func(_ uint8) bool { count++; return true })
	if count != 17 {
		t.Fatal(count)
	}
}

type report struct {
	*testing.T
	events []string
}

func (r *report) Logf(format string, args ...any) {
	r.events = append(r.events, fmt.Sprintf(format, args...))
}

func (r *report) Fatal(args ...any) {
	r.events = append(r.events, "fatal "+fmt.Sprint(args...))
}

func TestFailuresAreReproducible(t *testing.T) {
	config := Config{Cases: 10, Seed: 123}
	t.Run("invalid seed", func(t *testing.T) {
		r := &report{T: t}
		config.check(r, "abc", func(int) bool { t.Fatal("ran with a fallback seed"); return true })
		if len(r.events) != 1 || !strings.HasPrefix(r.events[0], "fatal invalid SEED") {
			t.Fatal(r.events)
		}
	})
	t.Run("counterexample", func(t *testing.T) {
		run := func() []string {
			r := &report{T: t}
			config.check(r, "-7", func(v uint64) bool {
				r.Logf("input %d", v)
				return false
			})
			return r.events
		}
		got := run()
		if len(got) != 3 || got[0] != "SEED=-7" || !strings.HasPrefix(got[1], "input ") ||
			!strings.HasPrefix(got[2], "fatal ") || !slices.Equal(got, run()) {
			t.Fatal(got)
		}
	})
}
