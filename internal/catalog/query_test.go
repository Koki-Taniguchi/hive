package catalog

import (
	"strings"
	"testing"
)

func TestQueryMatrix(t *testing.T) {
	views := []string{"", "all", "pinned", "running", "active", "settled", "snoozed", "archived"}
	positions := []Position{{}, {Pinned: true}, {Section: Settled}, {Section: Snoozed}, {Section: Archived}}
	for _, tc := range []struct {
		text    string
		allowed []string
	}{
		{"", []string{"01", "01234", "1", "013", "01", "2", "3", "4"}},
		{"abc", []string{"0123", "0123", "1", "013", "01", "2", "3", ""}},
	} {
		for i, state := range views {
			q := Query{State: state, Text: tc.text}
			if err := q.Validate(); err != nil {
				t.Fatal(q, err)
			}
			for j, p := range positions {
				running := j == 0 || j == 1 || j == 3
				if q.Includes(p, "/p", running) != strings.ContainsRune(tc.allowed[i], rune('0'+j)) {
					t.Fatal(q, p)
				}
			}
		}
	}
	for _, q := range []Query{{State: "nonexistent"}, {Text: " "}, {Text: "\xff"}, {Text: strings.Repeat("a", 4097)}} {
		if q.Validate() == nil {
			t.Fatal(q)
		}
	}
	if err := (Query{Text: strings.Repeat("a", 4096)}).Validate(); err != nil {
		t.Fatal(err)
	}
	q := Query{Project: "/p"}
	if !q.Matches() || !q.Includes(Position{}, "/p", false) || q.Includes(Position{}, "/p2", false) {
		t.Fatal(q)
	}
	if (Query{State: "running"}).Includes(Position{}, "/p", false) ||
		(Query{State: "pinned"}).Includes(Position{Pinned: true, Section: Snoozed}, "/p", true) {
		t.Fatal("hidden or idle in filtered view")
	}
	q.Text = "ABC"
	if !q.Matches("no", "xaBcY") || q.Matches("ab", "c") {
		t.Fatal(q)
	}
	q.Exact = true
	if !q.Matches("no", "ABC") || q.Matches("xABC", "abc") {
		t.Fatal(q)
	}
}
