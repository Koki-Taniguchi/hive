package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestApprovalOverlayAllowDenyAndFeedback(t *testing.T) {
	var errOut bytes.Buffer
	c := Client{
		ANSI: true,
		Err:  &errOut,
		Raw:  func() (func(), error) { return func() {}, nil },
	}
	a := agent.Approval{Run: "r1", Action: "bash", Details: "ls -la", Feedback: true}

	// 1) Hotkey 'y' allows immediately.
	dec := c.review(context.Background(), lineinput.New(strings.NewReader("y"), &errOut), a)
	if !dec.Allow || !strings.Contains(errOut.String(), "✓ Allowed") {
		t.Fatalf("allow got %+v, err=%q", dec, errOut.String())
	}

	// 2) Down arrow + Enter denies.
	errOut.Reset()
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("\x1b[B\r"), &errOut), a)
	if dec.Allow || dec.Message != "" || !strings.Contains(errOut.String(), "✗ Denied") {
		t.Fatalf("deny got %+v, err=%q", dec, errOut.String())
	}

	// 3) Up arrow (wraps to feedback) + Enter + reason line sends feedback.
	errOut.Reset()
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("\x1b[A\rshow diff only\r"), &errOut), a)
	if dec.Allow || dec.Message != "show diff only" {
		t.Fatalf("feedback got %+v", dec)
	}

	// 4) Feedback chosen with empty reason falls back to plain deny.
	errOut.Reset()
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("r\r"), &errOut), a)
	if dec.Allow || dec.Message != "" {
		t.Fatalf("empty feedback got %+v", dec)
	}

	// 5) Escape or EOF denies cleanly.
	for _, seq := range []string{"\x1b", ""} {
		dec = c.review(context.Background(), lineinput.New(strings.NewReader(seq), &errOut), a)
		if dec.Allow || dec.Message != "" {
			t.Fatalf("seq %q got %+v", seq, dec)
		}
	}

	// 6) Raw mode error falls back to cooked "yes" prompt.
	errOut.Reset()
	c.Raw = func() (func(), error) { return nil, errors.New("no tty") }
	dec = c.review(context.Background(), lineinput.New(strings.NewReader("yes\n"), &errOut), a)
	if !dec.Allow {
		t.Fatalf("cooked fallback failed: %+v", dec)
	}
}

func TestQuestionOverlaySelectionFreeformAndConfirm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var errOut bytes.Buffer
		c := Client{
			ANSI: true,
			Err:  &errOut,
			Raw:  func() (func(), error) { return func() {}, nil },
		}
		q := agent.Question{
			Run:         "r1",
			Origin:      "codex",
			Header:      "方式選択",
			Text:        "どちらにしますか？",
			Freeform:    true,
			ConfirmSend: true,
			Options: []agent.Option{
				{Label: "A案", Description: "シンプル"},
				{Label: "B案", Description: "高速"},
			},
		}

		// 1) Hotkey '2' selects B案, then 'y' confirms Codex send.
		ans := c.ask(context.Background(), lineinput.New(pausedKeys("2", "y"), &errOut), q)
		if !slices.Equal(ans, []string{"B案"}) {
			t.Fatalf("got %v", ans)
		}

		// 2) Hotkey '1' then 'n' cancels confirmation.
		ans = c.ask(context.Background(), lineinput.New(pausedKeys("1", "n"), &errOut), q)
		if len(ans) != 0 {
			t.Fatalf("expected cancel, got %v", ans)
		}

		// 3) Freeform option (Down x2 + Enter + text + 'y').
		qNoConfirm := q
		qNoConfirm.ConfirmSend = false
		ans = c.ask(context.Background(), lineinput.New(strings.NewReader("\x1b[B\x1b[B\rcustom idea\r"), &errOut), qNoConfirm)
		if !slices.Equal(ans, []string{"custom idea"}) {
			t.Fatalf("freeform got %v", ans)
		}

		// 4) Freeform with empty input declines; explicit decline option declines.
		ans = c.ask(context.Background(), lineinput.New(strings.NewReader("\x1b[B\x1b[B\r\r"), &errOut), qNoConfirm)
		if len(ans) != 0 {
			t.Fatalf("empty freeform got %v", ans)
		}
		ans = c.ask(context.Background(), lineinput.New(strings.NewReader("\x1b[A\r"), &errOut), qNoConfirm)
		if len(ans) != 0 {
			t.Fatalf("decline got %v", ans)
		}

		// 5) Multi-select is typed (1,2).
		qMulti := qNoConfirm
		qMulti.Multiple = true
		ans = c.ask(context.Background(), lineinput.New(strings.NewReader("1,2\r"), &errOut), qMulti)
		if !slices.Equal(ans, []string{"A案", "B案"}) {
			t.Fatalf("multi got %v", ans)
		}

		// 6) Narrow terminal truncates every overlay row strictly below terminal width so redraws never wrap.
		errOut.Reset()
		cNarrow := Client{
			ANSI:  true,
			Err:   &errOut,
			Raw:   func() (func(), error) { return func() {}, nil },
			Width: func() int { return 36 },
		}
		idx, ok := cNarrow.chooseOverlay(context.Background(), &errOut, lineinput.New(strings.NewReader("\x1b[B\r"), &errOut), "Very long approval title", []overlayChoice{
			{label: "[a] Always allow (session)", desc: "Auto-allow this tool for the rest of this session"},
			{label: "[n] Deny", desc: "Decline and return immediately"},
		})
		if !ok || idx != 1 {
			t.Fatalf("narrow overlay got (%d, %v)", idx, ok)
		}
		for row := range strings.SplitSeq(errOut.String(), "\r\n") {
			if i := strings.LastIndex(row, "\033[J"); i >= 0 {
				row = row[i+3:]
			}
			if w := lineinput.VisibleWidth(row); w > 35 {
				t.Fatalf("overlay row exceeded width-1 (35): %d (%q)", w, row)
			}
		}
	})
}

func TestTypedAnswersUseThePromptKeys(t *testing.T) {
	options := []agent.Option{{Label: "A"}, {Label: "B"}}
	const custom = "\x1b[B\x1b[B\r" // the entry after the two options
	long := "\x1b[200~" + strings.Repeat("x", 4097) + "\x1b[201~\r"
	for name, tc := range map[string]struct {
		q    agent.Question
		keys string
		want []string
		out  string
	}{
		"emacs keys":     {agent.Question{Options: options}, custom + "bc\x01a\x05d\x02\x02\x06\x0b!\r", []string{"abc!"}, "Answer > abc!"},
		"words":          {agent.Question{Options: options}, custom + "one two\x17three\x1bb\x15\r", []string{"three"}, ""},
		"wide":           {agent.Question{Options: options}, custom + "回答\x02\x7f解\r", []string{"解答"}, ""},
		"pasted lines":   {agent.Question{Options: options}, custom + "\x1b[200~a\r\tb\x1b[201~\r", []string{"a\n\tb"}, ""},
		"too long":       {agent.Question{Options: options}, custom + long + "short\r", []string{"short"}, "Invalid answer (max 4096 bytes)"},
		"cancelled":      {agent.Question{Options: options}, custom + "draft\x03next\r", nil, ""},
		"no options":     {agent.Question{}, "bc\x01a\r", []string{"abc"}, ""},
		"no answer":      {agent.Question{}, "\x03next\r", nil, ""},
		"end of input":   {agent.Question{}, "\x04next\r", nil, ""},
		"several":        {agent.Question{Options: options, Multiple: true}, ",2\x011\r", []string{"A", "B"}, ""},
		"several custom": {agent.Question{Options: options, Multiple: true}, "bc\x01=a\r", []string{"abc"}, ""},
		"confirmed":      {agent.Question{ConfirmSend: true}, "ok\res\x01y\r", []string{"ok"}, `Type "yes" to send ["ok"] to Codex`},
		"not confirmed":  {agent.Question{ConfirmSend: true}, "ok\rno\r", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			raw := 0
			c := Client{ANSI: true, Err: &out, Raw: func() (func(), error) {
				raw++
				return func() { raw-- }, nil
			}}
			q := tc.q
			q.Run, q.Origin, q.Text, q.Freeform = "r", "claude", "Which?", true
			got := c.ask(t.Context(), lineinput.New(strings.NewReader(tc.keys), &out), q)
			if !slices.Equal(got, tc.want) || raw != 0 || !strings.Contains(out.String(), tc.out) {
				t.Fatalf("got %q, raw %d\n%q", got, raw, out.String())
			}
		})
	}
}

func TestDenialFeedbackUsesThePromptKeys(t *testing.T) {
	long := "\x1b[200~" + strings.Repeat("x", 4097) + "\x1b[201~\r"
	for keys, want := range map[string]string{
		"rdiff only\x01show \r":            "show diff only",
		"r\x1b[200~first\rthen\x1b[201~\r": "first then",
		"r" + long + "short\r":             "short",
		"rdraft\x03next\r":                 "",
	} {
		var out bytes.Buffer
		c := Client{ANSI: true, Err: &out, Raw: func() (func(), error) { return func() {}, nil }}
		dec := c.review(t.Context(), lineinput.New(strings.NewReader(keys), &out), agent.Approval{Run: "r", Action: "bash", Feedback: true})
		if dec.Allow || dec.Message != want || strings.Contains(out.String(), "Denied with feedback") != (want != "") {
			t.Errorf("%.40q got %+v\n%q", keys, dec, out.String())
		}
	}
}

// The recorded rows must match the screen, unlike after an answer that the
// terminal echoes.
func TestEditedAnswerKeepsTheScreen(t *testing.T) {
	long := strings.Repeat("abcdefghi ", 8) // three rows
	for name, tc := range map[string]struct {
		keys, want string
		cancel     bool
	}{
		"short":                  {"bc\x01a\r", "Answer > abc", false},
		"cursor on first row":    {long + "\x01\r", "Answer > " + long, false},
		"first of several":       {"one\x1b\rtwo\x10\r", "Answer > one\n  two", false},
		"cancelled, first row":   {long + "\x01", "Answer > " + long, true},
		"cancelled, wide prompt": {"yes", "> yes", true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				term := newTestTerminal(40, 14)
				c, selection := recordedOn(term)
				ctx, cancel := context.WithCancel(t.Context())
				r, keys := io.Pipe()
				defer keys.Close()
				go func() {
					_, _ = io.WriteString(keys, tc.keys)
					synctest.Wait()
					cancel()
				}()
				prompt := "Answer > "
				if strings.HasPrefix(tc.want, "> ") {
					prompt = strings.Repeat("long ", 9) + " > "
				}
				fmt.Fprintln(c.Err, "above")
				if _, err := c.readAnswer(ctx, lineinput.New(r, io.Discard), prompt); (err != nil) != tc.cancel {
					t.Fatal(err)
				}
				fmt.Fprintln(c.Err, "below")
				recorded := strings.Join(selection.history, "\n")
				if !strings.HasSuffix(recorded, "\n"+tc.want+"\nbelow") || selection.settled != 0 {
					t.Errorf("recorded %q, settled %d", selection.history, selection.settled)
				}
				var rows []string
				for _, line := range selection.history {
					for _, row := range wrapSelection(nil, line, 40) {
						rows = append(rows, strings.TrimRight(row.text, " "))
					}
				}
				var screen []string
				for _, row := range term.screen() {
					screen = append(screen, strings.TrimRight(row, " "))
				}
				if got := strings.TrimRight(strings.Join(screen, "\n"), "\n"); got != strings.Join(rows, "\n") {
					t.Errorf("screen\n%s\nrecorded\n%s", got, strings.Join(rows, "\n"))
				}
			})
		})
	}
}

// A paste that a question interrupts must neither answer nor confirm it.
func TestInterruptedPasteDoesNotAnswer(t *testing.T) {
	for keys, want := range map[string][]string{
		"\x1b[200~ok\ryes\r\x1b[201~mine\ryes\r": {"mine"},
		"\x1b[200~ok\ryes\r\x03":                 nil,
	} {
		lr := lineinput.New(strings.NewReader(keys), io.Discard)
		c := Client{ANSI: true, Out: io.Discard, Err: io.Discard, HasInput: func() bool { return false }, Raw: func() (func(), error) { return func() {}, nil }}
		panel := c.withComposer(&lineinput.Editor{Reader: lr, Raw: c.Raw, Out: c.Out, ANSI: true, Chrome: true}).composer()
		k, _ := panel.keys.Next(t.Context())
		panel.form.Press(k)
		panel.suspend()
		ctx := context.WithValue(t.Context(), interruptedInput{}, panel)
		got := c.ask(ctx, lr, agent.Question{Run: "r", Origin: "codex", Text: "?", Freeform: true, ConfirmSend: true})
		panel.resume()
		if !slices.Equal(got, want) || panel.form.Pasting() != (want == nil) {
			t.Errorf("%q: got %q, pasting %v", keys, got, panel.form.Pasting())
		}
	}
}

// Without an input box, the rest of a paste goes from dialog to dialog.
func TestCancelledDialogKeepsThePaste(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, keys := io.Pipe()
		in := lineinput.New(r, io.Discard)
		c := Client{ANSI: true, Err: io.Discard, Raw: func() (func(), error) { return func() {}, nil }}
		press := func(text string) { _, _ = io.WriteString(keys, text) }
		approval := agent.Approval{Run: "r", Action: "bash", Details: "ls"}
		cancelled := func(text string, dialog func(context.Context)) {
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				press(text)
				synctest.Wait()
				cancel()
			}()
			dialog(ctx)
		}
		cancelled("\x1b[200~x", func(ctx context.Context) { c.review(ctx, in, approval) })
		cancelled("\ry", func(ctx context.Context) {
			if dec := c.review(ctx, in, approval); dec.Allow {
				t.Error("the paste allowed the action")
			}
		})
		go press("\ra\x1b[201~mine\r")
		if got := c.ask(t.Context(), in, agent.Question{Run: "r", Origin: "codex", Text: "?", Freeform: true}); !slices.Equal(got, []string{"mine"}) {
			t.Errorf("answered %q", got)
		}
		go press("n")
		if dec := c.review(t.Context(), in, approval); dec.Allow {
			t.Error("n allowed the action")
		}
	})
}

// The key that follows a cancelled dialog must reach the next one: losing the
// "n" of "n, Enter" would allow the action.
func TestCancelledDialogDoesNotLoseTheNextKey(t *testing.T) {
	question := agent.Question{Run: "r", Origin: "codex", Text: "?", Freeform: true}
	for name, cancelled := range map[string]func(Client, context.Context, lineReader){
		"approval": func(c Client, ctx context.Context, in lineReader) {
			c.review(ctx, in, agent.Approval{Run: "r", Action: "bash", Details: "old"})
		},
		"answer": func(c Client, ctx context.Context, in lineReader) { c.ask(ctx, in, question) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, keys := io.Pipe()
				defer keys.Close()
				in := lineinput.New(r, io.Discard)
				c := Client{ANSI: true, Err: io.Discard, Raw: func() (func(), error) { return func() {}, nil }}
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(time.Second, cancel)
				cancelled(c, ctx, in)

				go func() {
					for _, key := range []string{"n", "\r"} {
						synctest.Wait()
						_, _ = io.WriteString(keys, key)
					}
				}()
				if dec := c.review(t.Context(), in, agent.Approval{Run: "r", Action: "bash", Details: "new"}); dec.Allow {
					t.Error("n, Enter allowed the action")
				}
				r.Close()
			})
		})
	}
}

func TestUnansweredApprovalIsDenied(t *testing.T) {
	a := agent.Approval{Run: "r", Action: "claude Bash", Details: `{"command":"rm -rf /Volumes/x"}`, Reason: "Dangerous rm\x1b[2J", Timeout: 10 * time.Minute, Feedback: true}
	for name, tc := range map[string]struct {
		raw, ansi, feedback bool
	}{"overlay": {true, true, true}, "plain": {false, false, true}, "no feedback": {true, true, false}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				c := Client{ANSI: tc.ansi, Err: &out}
				if tc.raw {
					c.Raw = func() (func(), error) { return func() {}, nil }
				}
				r, keys := io.Pipe()
				defer keys.Close()
				a := a
				a.Feedback = tc.feedback
				start := time.Now()
				dec := c.review(t.Context(), lineinput.New(r, io.Discard), a)
				if dec.Allow || strings.Contains(dec.Message, "did not answer in 10 minutes") != tc.feedback || time.Since(start) != a.Timeout {
					t.Fatalf("%+v after %v", dec, time.Since(start))
				}
				for _, want := range []string{"reason: Dangerous rm", "denied automatically if not answered in 10 minutes", "✗ Denied: no answer in 10 minutes"} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("missing %q in %q", want, out.String())
					}
				}
				if strings.Contains(out.String(), "\x1b[2J") {
					t.Error("the reason controls the terminal")
				}
			})
		})
	}
}

func TestApprovalWaitsForFeedbackAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		c := Client{ANSI: true, Err: &out, Raw: func() (func(), error) { return func() {}, nil }}
		a := agent.Approval{Run: "r", Action: "claude Bash", Timeout: 10 * time.Minute, Feedback: true}
		r, keys := io.Pipe()
		go func() {
			time.Sleep(9 * time.Minute)
			_, _ = io.WriteString(keys, "r")
			time.Sleep(5 * time.Minute) // still typing
			_, _ = io.WriteString(keys, "use trash\r")
		}()
		in := lineinput.New(r, io.Discard)
		if dec := c.review(t.Context(), in, a); dec.Message != "use trash" {
			t.Fatalf("%+v\n%q", dec, out.String())
		}
		// A stopped turn is not an unanswered question.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		out.Reset()
		if dec := c.review(ctx, in, a); dec != (agent.Decision{}) || strings.Contains(out.String(), "no answer") {
			t.Fatalf("%+v\n%q", dec, out.String())
		}
		keys.Close()
	})
}
