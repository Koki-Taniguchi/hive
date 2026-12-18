package transcript

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExchangeTimestampsCannotMoveBackOrIntoTheFuture(t *testing.T) {
	now := time.Unix(20, 0)
	old := time.Unix(1, 0)
	newer := time.Unix(5, 0)
	in := Selection{Messages: []Message{
		{User: true, Text: "first", At: old}, {Text: "a", At: newer}, {Text: "b", At: old},
		{User: true, Text: "second", At: old}, {Text: "future", At: now.Add(time.Hour)},
		{User: true, Text: "third"},
	}}
	want := []Exchange{
		{Prompt: "first", Reply: "a\n\nb", Started: old, Ended: newer, Answered: true},
		{Prompt: "second", Reply: "future", Started: old, Ended: now, Answered: true},
		{Prompt: "third", Started: now, Ended: now},
	}
	if got := in.Exchanges(now); !slices.Equal(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestOnlyFirstImportSeparatesRetainedOpeningFromSuffix(t *testing.T) {
	s := Session{messages: []Message{{User: true, Text: "first"}, {User: true, Text: "second"}, {Text: "a"}, {Text: "b"}, {Text: "c"}}}
	old, err := (Session{messages: s.messages[:1]}).Select(Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := s.selectWithin(Cursor{}, 3, 1024)
	if err != nil {
		t.Fatal(err)
	}
	got := initial.Exchanges(time.Now())
	if len(got) != 2 || got[0].Prompt != "first" || got[0].Answered || got[1].Prompt != "" || got[1].Reply != "b\n\nc" {
		t.Fatal(got)
	}
	more, err := s.selectWithin(old.Cursor, 3, 1024)
	if err != nil {
		t.Fatal(err)
	}
	got = more.Exchanges(time.Now())
	if len(got) != 1 || got[0].Prompt != "" || got[0].Reply != "a\n\nb\n\nc" {
		t.Fatal(got)
	}
}

func TestEveryShortRoleSequenceGroupsContiguousReplies(t *testing.T) {
	// A reference parser consumes a request followed by a run of responses.
	// Include suffixes starting with an assistant and unanswered requests.
	now := time.Unix(1, 0)
	for n := 0; n <= 8; n++ {
		for mask := 0; mask < 1<<n; mask++ {
			var s Selection
			for i := range n {
				s.Messages = append(s.Messages, Message{User: mask&(1<<i) != 0, Text: fmt.Sprint(i)})
			}
			var want []Exchange
			rest := s.Messages
			for len(rest) > 0 {
				x := Exchange{Started: now, Ended: now}
				if rest[0].User {
					x.Prompt = rest[0].Text
					rest = rest[1:]
				}
				var parts []string
				for len(rest) > 0 && !rest[0].User {
					parts = append(parts, rest[0].Text)
					rest = rest[1:]
				}
				x.Answered = len(parts) > 0
				x.Reply = strings.Join(parts, "\n\n")
				want = append(want, x)
			}
			if got := s.Exchanges(now); !slices.Equal(got, want) {
				t.Fatalf("%+v: got %+v want %+v", s.Messages, got, want)
			}
		}
	}
}

func TestSingleOmissionSeparatesTheOpening(t *testing.T) {
	s := Session{messages: []Message{{User: true, Text: "request"}, {Text: "a"}, {Text: "b"}}}
	for _, limit := range []int{2, 3} {
		selected, err := s.selectWithin(Cursor{}, limit, 1024)
		if err != nil {
			t.Fatal(err)
		}
		pairs := selected.Exchanges(time.Unix(1, 0))
		if limit == 3 {
			if len(pairs) != 1 || pairs[0].Reply != "a\n\nb" {
				t.Fatal(pairs)
			}
		} else if len(pairs) != 2 || pairs[0].Answered || pairs[1].Reply != "b" {
			t.Fatal(pairs)
		}
	}
}
