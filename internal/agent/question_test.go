package agent

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func singleChoice() Question {
	return Question{Run: "r", Origin: "codex", Text: "Which?", Options: []Option{{Label: "One "}, {Label: "Two"}}}
}

func TestQuestionRejectsMalformedFieldsBeforeAsking(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Question)
	}{
		{"blank_run", func(q *Question) { q.Run = " " }},
		{"blank_origin", func(q *Question) { q.Origin = " " }},
		{"blank_text", func(q *Question) { q.Text = " " }},
		{"run_escape", func(q *Question) { q.Run = "\x1b" }},
		{"origin_newline", func(q *Question) { q.Origin = "\n" }},
		{"header_bidi", func(q *Question) { q.Header = "\u202e" }},
		{"text_utf8", func(q *Question) { q.Text = "\xff" }},
		{"no_choice", func(q *Question) { q.Options = nil }},
		{"blank_label", func(q *Question) { q.Options[0].Label = " " }},
		{"ambiguous_label", func(q *Question) { q.Options[0].Label = " Two" }},
		{"control_in_label", func(q *Question) { q.Options[0].Label = "ok\t" }},
		{"description_utf8", func(q *Question) { q.Options[0].Description = "\xff" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := singleChoice()
			tc.change(&q)
			h := Hooks{Input: func(Question) []string { t.Fatal("displayed malformed prompt"); return nil }}
			if q.Valid() || h.Answer(q) != nil || q.Check([]string{"Two"}) != nil {
				t.Fatal("accepted malformed prompt")
			}
		})
	}
}

func TestQuestionByteLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		max  int
		set  func(*Question, string)
	}{
		{"run", 256, func(q *Question, v string) { q.Run = v }},
		{"origin", 512, func(q *Question, v string) { q.Origin = v }},
		{"header", 512, func(q *Question, v string) { q.Header = v }},
		{"text", 16384, func(q *Question, v string) { q.Text = v }},
		{"label", 512, func(q *Question, v string) { q.Options[0].Label = v }},
		{"description", 4096, func(q *Question, v string) { q.Options[0].Description = v }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, size := range []int{tc.max - 1, tc.max, tc.max + 1} {
				q := singleChoice()
				tc.set(&q, "問"+strings.Repeat("x", size-len("問")))
				if q.Valid() != (size <= tc.max) {
					t.Fatalf("wrong validity at %d bytes", size)
				}
			}
		})
	}
}

func TestQuestionChoiceCount(t *testing.T) {
	for _, n := range []int{1, 15, 16, 17} {
		q := singleChoice()
		q.Options = make([]Option, n)
		for i := range q.Options {
			q.Options[i].Label = fmt.Sprint(i)
		}
		if q.Valid() != (n <= 16) {
			t.Fatal(n)
		}
	}
}

func TestSingleChoiceRequiresOneExactLabel(t *testing.T) {
	q := singleChoice()
	if !q.Valid() || (Hooks{}).Answer(q) != nil || !slices.Equal(q.Check([]string{"One "}), []string{"One "}) {
		t.Fatal("single choice")
	}
	for _, in := range [][]string{nil, {}, {"One"}, {"One ", "Two"}} {
		if got := q.Check(in); got != nil {
			t.Fatalf("accepted %q", in)
		}
	}
}

func TestMultipleChoiceRejectsDuplicatesAndMixedFreeText(t *testing.T) {
	q := singleChoice()
	q.Multiple = true
	q.Freeform = true
	if got := q.Check([]string{"Two", "One "}); !slices.Equal(got, []string{"Two", "One "}) {
		t.Fatal(got)
	}
	for _, in := range [][]string{{"Two", "Two"}, {"One ", "Two", "One "}, {"Two", "also"}} {
		if got := q.Check(in); got != nil {
			t.Fatalf("accepted %q", in)
		}
	}
}

func TestFreeTextDoesNotRequireOptions(t *testing.T) {
	q := singleChoice()
	q.Options = nil
	q.Freeform = true
	for _, v := range []string{"", "\x00", "\r", "\n", "\xff", "\u202e", "  ", "\n\t", "a\rb", strings.Repeat("a", 4097)} {
		if q.Check([]string{v}) != nil {
			t.Fatal("invalid text", v)
		}
	}
	for _, v := range []string{"yes", "1", "回答", "one\n\ttwo", strings.Repeat("a", 4096)} {
		if !slices.Equal(q.Check([]string{v}), []string{v}) {
			t.Fatal("missing", v)
		}
	}
}

func TestResponseNeverInventsOrNormalizesLabelsProperty(t *testing.T) {
	q := Question{Run: "r", Origin: "c", Text: "?", Options: []Option{{Label: "one"}, {Label: "two"}}, Multiple: true}
	testprop.Config{Cases: 1500}.Check(t, func(input []bool) bool {
		answers := make([]string, 0, len(input))
		counts := map[bool]int{}
		for _, two := range input {
			label := "one"
			if two {
				label = "two"
			}
			answers = append(answers, label)
			counts[two]++
		}
		got := (Hooks{Input: func(Question) []string { return answers }}).Answer(q)
		if len(input) == 0 || counts[true] > 1 || counts[false] > 1 {
			return got == nil
		}
		return slices.Equal(got, answers)
	})
}
