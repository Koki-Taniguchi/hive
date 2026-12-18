package terminal

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

type lineFunc func(context.Context) (string, error)

func (f lineFunc) ReadLine(ctx context.Context) (string, error) { return f(ctx) }

// A terminal can signal EOF only once to each dialogue.
func script(t *testing.T, text string) lineReader {
	t.Helper()
	eof := false
	return lineFunc(func(ctx context.Context) (string, error) {
		if eof {
			t.Fatal("read after EOF")
		}
		if text == "" {
			eof = true
			return "", io.EOF
		}
		line, rest, _ := strings.Cut(text, "\n")
		text = rest
		return line, nil
	})
}

// Fail at the first unexpected read. A loop that swallows EOF should give
// a local assertion, not hang until a whole test process times out.
func answers(t *testing.T, lines ...string) lineReader {
	t.Helper()
	t.Cleanup(func() {
		if len(lines) != 0 {
			t.Errorf("%d unused answers", len(lines))
		}
	})
	return lineFunc(func(context.Context) (string, error) {
		if len(lines) == 0 {
			t.Fatal("unexpected attempt to read another answer")
		}
		v := lines[0]
		lines = lines[1:]
		return v, nil
	})
}

func TestApprovalConsumesOnlyAnExplicitYes(t *testing.T) {
	for _, feedback := range []bool{false, true} {
		for _, line := range []string{"yes", "no", "YES", "yes ", "", " ", "理由を伝える", "\x00", strings.Repeat("x", 4097)} {
			var b strings.Builder
			a := agent.Approval{Run: "run", Action: "edit", Details: "path\nnext", Feedback: feedback}
			got := (Client{Err: &b}).review(t.Context(), answers(t, line), a)
			want := agent.Decision{Allow: line == "yes"}
			if feedback && (line == "YES" || line == "yes " || line == "理由を伝える") {
				want.Message = line
			}
			if got != want {
				t.Fatal(feedback, len(line), got)
			}
			out := b.String()
			if !strings.Contains(out, "Approval required run") || !strings.Contains(out, "\"edit\"\n\"path\\nnext\"") || !strings.Contains(out, `Type "yes" to allow once`) || strings.Contains(out, "as feedback") != feedback {
				t.Fatal(out)
			}
		}
	}
}

func TestPartialOrCancelledAnswerIsNotConsent(t *testing.T) {
	c := Client{Err: io.Discard}
	q := agent.Question{Run: "run", Origin: "cli", Text: "choose", Freeform: true}
	for _, stage := range []string{"approval", "question", "confirm"} {
		for _, stop := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			calls := 0
			q.ConfirmSend = stage == "confirm"
			in := lineFunc(func(context.Context) (string, error) {
				calls++
				if calls == 1 && stage == "confirm" {
					return "answer", nil
				}
				if stop {
					cancel()
					return "yes", nil
				}
				return "yes", io.ErrUnexpectedEOF
			})
			if stage == "approval" {
				if got := c.review(ctx, in, agent.Approval{Feedback: true}); got != (agent.Decision{}) {
					t.Fatal(stage, stop, got)
				}
			} else if got := c.ask(ctx, in, q); got != nil {
				t.Fatal(stage, stop, got)
			}
			cancel()
			if calls == 0 || (calls == 2) != (stage == "confirm") {
				t.Fatal(stage, stop, calls)
			}
			if got := c.review(ctx, answers(t), agent.Approval{}); got != (agent.Decision{}) {
				t.Fatal(got)
			}
		}
	}
}

func TestQuestionMenuMatchesAcceptedAnswers(t *testing.T) {
	q := agent.Question{Run: "run", Origin: "cli", Header: "scope", Text: "where?", Options: []agent.Option{{Label: "A", Description: "first"}, {Label: "B", Description: "second"}}}
	for mask := range 8 {
		var b strings.Builder
		q.Multiple, q.Freeform, q.ConfirmSend = mask&1 != 0, mask&2 != 0, mask&4 != 0
		lines := []string{"0", "2"}
		if q.ConfirmSend {
			lines = append(lines, "yes")
		}
		if got := (Client{Err: &b}).ask(t.Context(), answers(t, lines...), q); !slices.Equal(got, []string{"B"}) {
			t.Fatal(mask, got)
		}
		out := b.String()
		for _, marker := range []string{"[Question run · cli] scope\nwhere?", "1. \"A\"  first\n  2. \"B\"  second", "Leave blank to skip", "Never enter secrets", "Invalid answer"} {
			if !strings.Contains(out, marker) {
				t.Fatal(mask, marker, out)
			}
		}
		hint := "Number"
		if q.Multiple {
			hint += " (comma-separated, e.g. 1,2)"
		}
		if q.Freeform {
			hint += " or =custom"
		}
		if strings.Count(out, hint+" > ") != 2 || strings.Contains(out, "external app") != q.ConfirmSend || strings.Contains(out, `Type "yes" to send ["B"] to Codex`) != q.ConfirmSend {
			t.Fatal(mask, out)
		}
	}
}

type cancelOnWrite struct{ cancel context.CancelFunc }

func (w cancelOnWrite) Write(data []byte) (int, error) { w.cancel(); return len(data), nil }

func TestQuestionCancelledDuringDisplayDoesNotRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := Client{Err: cancelOnWrite{cancel}}
	got := c.ask(ctx, answers(t), agent.Question{Run: "test", Origin: "cli", Text: "choose", Freeform: true})
	if got != nil || ctx.Err() == nil {
		t.Fatal(got)
	}
}

func TestDecliningAQuestionDoesNotReadTheNextPrompt(t *testing.T) {
	q := agent.Question{Run: "run", Origin: "cli", Text: "question", Freeform: true}
	for _, line := range []string{"", "  ", "\t", "\x1b", "自由回答"} {
		var b strings.Builder
		got := (Client{Err: &b}).ask(t.Context(), answers(t, line), q)
		var want []string
		if line == "自由回答" {
			want = []string{line}
		}
		if !slices.Equal(got, want) || !strings.HasSuffix(b.String(), "Answer > ") {
			t.Fatal(line, b.String(), got)
		}
	}
}

func TestOnlyNumberedChoicesOrExplicitFreeformAreAccepted(t *testing.T) {
	q := agent.Question{Run: "run", Origin: "cli", Text: "question", Options: []agent.Option{{Label: "a"}, {Label: "b"}}}
	for _, free := range []bool{false, true} {
		q.Freeform = free
		for _, text := range []string{"a", "b", "=a", "=other", "1", " 1 ", "+1", "02", "1,2", "2,2", "0"} {
			var want []string
			switch {
			case free && strings.HasPrefix(text, "="):
				want = []string{text[1:]}
			case strings.TrimSpace(text) == "1":
				want = []string{"a"}
			}
			if got := parseAnswer(q, text); !slices.Equal(got, want) {
				t.Fatal(free, text, got)
			}
		}
	}
}
