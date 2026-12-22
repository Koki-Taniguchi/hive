package meter

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

//go:fix inline
func money(n float64) *float64 { return new(n) }
func TestPeriodAndPrices(t *testing.T) {
	for _, test := range []struct {
		p    string
		days int
	}{{"24h", 1}, {"7d", 7}, {"30d", 30}, {"90d", 90}} {
		if got, err := Duration(test.p); err != nil || got != time.Duration(test.days)*24*time.Hour {
			t.Fatal(test, got, err)
		}
	}
	if _, err := Summarize(time.Now(), "1w", "", Prices{}, nil); !errors.Is(err, ErrPeriod) {
		t.Fatal(err)
	}
	for _, p := range []Prices{
		{Models: map[string]Price{"no-agent": {Input: new(float64(1))}}},
		{Models: map[string]Price{"a/m": {}}}, {Models: map[string]Price{"a/m": {Read: new(float64(-1))}}},
		{Models: map[string]Price{"a/m": {Output: new(math.NaN())}}}, {Models: map[string]Price{"a/m": {Write: new(math.Inf(1))}}},
		{Aliases: map[string]string{"a/q": "b/q"}}, {Aliases: map[string]string{"a/q": "a/q"}},
		{Aliases: map[string]string{"a/q": "a/a", "a/a": "a/r"}}, {Aliases: map[string]string{"a/q": "a/"}},
		{Aliases: map[string]string{"a/q": "a/x"}, Models: map[string]Price{"a/q": {Input: new(float64(0))}}},
	} {
		if _, err := Summarize(time.Now(), "24h", "", p, nil); !errors.Is(err, ErrPrices) {
			t.Fatal(p, err)
		}
	}
	price := Price{Input: new(float64(1)), Output: new(float64(5)), Read: new(.25), Write: new(float64(2))}
	if v := price.estimate(Tokens{Input: 1_000_000, Output: 2_000_000, Read: 4_000_000, Write: 3_000_000}); v == nil || *v != 18 {
		t.Fatal(v)
	}
	if v := (Price{Input: new(float64(1))}).estimate(Tokens{Read: 5}); v != nil {
		t.Fatal(*v)
	}
	if v := (Price{Input: new(math.MaxFloat64)}).estimate(Tokens{Input: 2_000_000}); v != nil {
		t.Fatal(*v)
	}
}

func TestNoDoubleCountingOrPartialCosts(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	v := Tokens{Input: 1_000_000, Output: 100_000, Read: 3_000_000}
	in := Record{Provider: "claude", Model: "m", Profile: "p", Ended: now, Tokens: v.Total(), Breakdown: &v}
	other := in
	other.Model = "alias"
	other.Ended = now.Add(-24 * time.Hour)
	older := other
	older.Ended = older.Ended.Add(-time.Nanosecond)
	future := in
	future.Ended = now.Add(time.Nanosecond)
	missing := in
	missing.Profile = "q"
	missing.Tokens = nil
	partial := missing
	partial.Tokens = v.Total()
	invalid := partial
	invalid.Breakdown = &Tokens{Input: 2}
	different := in
	different.Provider = "pi"
	prices := Prices{Models: map[string]Price{"claude/m": {Input: new(float64(1)), Read: new(float64(0)), Output: new(float64(5))}}, Aliases: map[string]string{"claude/alias": "claude/m"}}
	rows := []Record{future, different, missing, partial, older, in, other, invalid}
	report, err := Summarize(now, "24h", "", prices, rows)
	if err != nil || len(report.Rows) != 3 || report.Period != "24h" || report.From != other.Ended || report.Until != now {
		t.Fatal(report, err)
	}
	g := report.Rows[0]
	if g.Provider != "claude" || g.Model != "m" || g.Profile != "p" || g.Turns != 2 || g.Measured != 2 || g.Detailed != 2 || g.Tokens != 8_200_000 || g.Breakdown != *Add(&v, &v) || g.CachePercent == nil || *g.CachePercent != 75 || g.APIUSD == nil || *g.APIUSD != 3 {
		t.Fatal(g)
	}
	if g := report.Rows[1]; g.Turns != 3 || g.Measured != 2 || g.Detailed != 1 || g.Tokens != 8_200_000 || g.APIUSD != nil {
		t.Fatal(g)
	}
	if g := report.Rows[2]; g.Provider != "pi" || g.APIUSD != nil {
		t.Fatal(g)
	}
	if only, err := Summarize(now, "24h", "alias", prices, rows); err != nil || len(only.Rows) != 1 || only.Rows[0].Turns != 1 {
		t.Fatal(only, err)
	}
	max := int64(math.MaxInt64)
	over := in
	over.Tokens = &max
	if _, err := Summarize(now, "7d", "", prices, []Record{in, over}); !errors.Is(err, ErrOverflow) {
		t.Fatal(err)
	}
}
func TestReportPermutationProperty(t *testing.T) {
	now := time.Unix(1234567, 0)
	f := func(amounts []uint16) bool {
		var r []Record
		for i, n := range amounts {
			v := int64(n)
			r = append(r, Record{Ended: now, Tokens: &v, Provider: []string{"b", "a"}[i%2]})
		}
		a, err := Summarize(now, "30d", "", Prices{}, r)
		slices.Reverse(r)
		b, err2 := Summarize(now, "30d", "", Prices{}, r)
		return err == nil && err2 == nil && slices.Equal(a.Rows, b.Rows)
	}
	testprop.Config{Cases: 100}.Check(t, f)
}
func TestModelKeyAndRateBoundaries(t *testing.T) {
	key := "a/" + strings.Repeat("v", 1022)
	if !validKey(key) {
		t.Fatal("1024 byte key")
	}
	for _, k := range []string{"/m", "m/", "m", key + "a", "a/\r", "\tm/b", "a/b\nc"} {
		if validKey(k) {
			t.Fatal(k)
		}
	}
	if (Prices{Aliases: map[string]string{"a/": "a/x"}}).Validate() == nil {
		t.Fatal("missing alias model")
	}
	largest := Price{Input: new(math.MaxFloat64)}
	if err := (Prices{Models: map[string]Price{"c/m": largest}}).Validate(); err != nil {
		t.Fatal(err)
	}
	if e := largest.estimate(Tokens{Input: 1_000_000}); e == nil || *e != math.MaxFloat64 {
		t.Fatal(e)
	}
}
func TestPartialUsageBoundaries(t *testing.T) {
	now := time.Now()
	at := func(profile string, v Tokens) Record {
		return Record{Provider: "c", Model: "short", Profile: profile, Ended: now, Tokens: v.Total(), Breakdown: &v}
	}
	single := at("a", Tokens{Write: 1})
	empty := at("b", Tokens{})
	neg := int64(-1)
	bad := at("c", Tokens{})
	bad.Tokens = &neg
	badDetails := at("c", Tokens{Output: 3})
	badDetails.Breakdown = &Tokens{Read: -1}
	v, err := Summarize(now, "7d", "full", Prices{Aliases: map[string]string{"c/short": "c/full"}}, []Record{single, empty, bad, badDetails})
	if err != nil || len(v.Rows) != 3 {
		t.Fatal(v, err)
	}
	if a := v.Rows[0]; a.CachePercent == nil || *a.CachePercent != 0 || a.Model != "full" {
		t.Fatal(a)
	}
	if b := v.Rows[1]; b.APIUSD != nil || b.Measured != 1 || b.Detailed != 1 || b.CachePercent != nil {
		t.Fatal(b)
	}
	if c := v.Rows[2]; c.Measured != 1 || c.Tokens != 3 || c.Detailed != 0 || c.Turns != 2 {
		t.Fatal(c)
	}
}

func TestGroupedRowsKeepProjectsAndSessionsApart(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := func(project, session string, age time.Duration, v *Tokens) Record {
		r := Record{Project: project, Session: session, Title: "title-" + session, Provider: "claude", Model: "m", Profile: "p", Ended: now.Add(-age), Breakdown: v}
		if v != nil {
			r.Tokens = v.Total()
		}
		return r
	}
	year := 365 * 24 * time.Hour
	unmeasured := at("", "c", 0, nil)
	unmeasured.Ended = time.Time{}
	rows := []Record{
		at("/b", "a", 0, &Tokens{Input: 1, Output: 2}), at("/a", "b", 0, &Tokens{Input: 4, Output: 8}),
		at("/a", "a", 0, &Tokens{Input: 16}), at("/a", "a", 2*year, &Tokens{Output: 32}), unmeasured,
		at("/a", "a", -time.Second, &Tokens{Input: 64}),
	}
	v, err := Summarize(now, "all", "", Prices{}, rows)
	if err != nil || !v.From.IsZero() || v.Until != now {
		t.Fatal(v, err)
	}
	want := []Group{
		{Session: "c", Title: "title-c", Turns: 1},
		{Project: "/a", Session: "a", Title: "title-a", Turns: 2, Measured: 2, Detailed: 2, Tokens: 48, Breakdown: Tokens{Input: 16, Output: 32}},
		{Project: "/a", Session: "b", Title: "title-b", Turns: 1, Measured: 1, Detailed: 1, Tokens: 12, Breakdown: Tokens{Input: 4, Output: 8}},
		{Project: "/b", Session: "a", Title: "title-a", Turns: 1, Measured: 1, Detailed: 1, Tokens: 3, Breakdown: Tokens{Input: 1, Output: 2}},
	}
	for i := range v.Rows {
		v.Rows[i].CachePercent = nil
	}
	for i := range want {
		want[i].Provider, want[i].Model, want[i].Profile = "claude", "m", "p"
	}
	if !slices.Equal(v.Rows, want) {
		t.Fatalf("got %+v want %+v", v.Rows, want)
	}
	for _, by := range []string{"", "project", "session"} {
		if err := ValidateGroup(by); err != nil {
			t.Fatal(by, err)
		}
	}
	if err := ValidateGroup("model"); !errors.Is(err, ErrGroup) {
		t.Fatal(err)
	}
}
