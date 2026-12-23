package terminal

import (
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func japanese() domain.Language {
	lang, _ := domain.LanguageByCode("ja")
	return lang
}

func japaneseSettings() (domain.Settings, error) {
	return domain.Settings{Defaults: domain.Preferences{Language: "ja"}}, nil
}

// translationCall is one request, answered by the test.
type translationCall struct {
	text   string
	answer chan string
}

func (c translationCall) reply(ctx context.Context) (string, error) {
	select {
	case text := <-c.answer:
		if text == "" {
			return "", errors.New("no answer")
		}
		return text, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func startTranslator(t *testing.T) (*translator, chan translationCall, chan struct{}) {
	calls, done := make(chan translationCall, 16), make(chan struct{}, 16)
	tr := newTranslator(t.Context(), japanese(), func(ctx context.Context, text string) (string, error) {
		c := translationCall{text, make(chan string)}
		calls <- c
		return c.reply(ctx)
	}, func() { done <- struct{}{} })
	t.Cleanup(tr.stop)
	return tr, calls, done
}

func TestTranslatorBatchesInParallelAndKeepsOrder(t *testing.T) {
	tr, calls, done := startTranslator(t)
	tr.add(0, passage{agent: "a", text: "one", paragraph: true})
	tr.add(0, passage{agent: "a", text: "日本語の段落です。", paragraph: true})
	tr.add(0, passage{agent: "a", text: "- item", paragraph: false})
	tr.add(0, passage{agent: "a", text: "two", paragraph: true})
	tr.add(0, passage{agent: "b", text: "child", paragraph: true})
	if len(calls) != 0 {
		t.Fatal("started before the block ended")
	}
	tr.flush()
	first, second := <-calls, <-calls
	if first.text != "one\n- item\n\ntwo" {
		first, second = second, first
	}
	if first.text != "one\n- item\n\ntwo" || second.text != "child" {
		t.Fatalf("%q, %q", first.text, second.text)
	}
	long := strings.Repeat("x", translationBatch)
	tr.add(0, passage{agent: "a", text: long, paragraph: true}) // long enough to start at once
	third := <-calls
	// Every call is taken, so these share the next one.
	tr.add(0, passage{agent: "a", text: "four", paragraph: true})
	tr.flush()
	tr.add(0, passage{agent: "a", text: "five", paragraph: true})
	tr.flush()
	second.answer <- "子"
	<-done
	if fourth := <-calls; third.text != long || fourth.text != "four\n\nfive" {
		t.Fatalf("%q", fourth.text)
	}
	if got := tr.take(); got != nil {
		t.Fatalf("out of order: %+v", got)
	}
	first.answer <- "一"
	<-done
	if got := tr.take(); len(got) != 2 || got[0] != (passage{agent: "a", text: "一"}) || got[1] != (passage{agent: "b", text: "子"}) {
		t.Fatalf("%+v", got)
	}
}

func TestTranslatorSplitsAndSkipsLongText(t *testing.T) {
	tr, calls, _ := startTranslator(t)
	tr.add(0, passage{agent: "a", text: strings.Repeat("x", maxTranslation+1), paragraph: true})
	tr.flush()
	if len(calls) != 0 || len(tr.waiting) != 0 {
		t.Fatal("queued an oversized line")
	}
	for range maxTranslations {
		tr.add(0, passage{agent: "a", text: strings.Repeat("y", translationBatch), paragraph: true})
		<-calls
	}
	big := strings.Repeat("z", maxTranslation-1)
	tr.add(0, passage{agent: "a", text: big, paragraph: true})
	tr.add(0, passage{agent: "a", text: "rest", paragraph: true})
	if tr.size != len(big)+4 {
		t.Fatal(tr.size)
	}
	tr.mu.Lock()
	tr.running = 0
	tr.mu.Unlock()
	tr.flush()
	texts := []string{(<-calls).text, (<-calls).text}
	if !(texts[0] == big && texts[1] == "rest" || texts[1] == big && texts[0] == "rest") || tr.size != 0 {
		t.Fatal(len(texts[0]), len(texts[1]), tr.size)
	}
}

func TestTranslatorStopsAfterRepeatedFailures(t *testing.T) {
	tr, calls, done := startTranslator(t)
	for i, answer := range []string{"", "ok", "", ""} {
		tr.add(0, passage{agent: "a", text: "text", paragraph: true})
		tr.flush()
		(<-calls).answer <- answer
		<-done
		if got := len(tr.take()); (got == 1) != (answer != "") {
			t.Fatal(i, got)
		}
		if err := tr.problem(); (err != nil) != (i == 3) {
			t.Fatal(i, err)
		}
	}
	tr.add(0, passage{agent: "a", text: "ignored", paragraph: true})
	tr.flush()
	if len(calls) != 0 || tr.problem() != nil {
		t.Fatal("continued after giving up")
	}
	var none *translator // translation is off
	none.add(0, passage{})
	none.flush()
	none.stop()
	if none.take() != nil || none.problem() != nil {
		t.Fatal("nil translator")
	}
}

func TestTranslatorCancelsTheRestAfterFailures(t *testing.T) {
	tr, calls, done := startTranslator(t)
	var slow translationCall
	for i := range maxTranslations {
		tr.add(0, passage{agent: "a", text: "text", paragraph: true})
		tr.flush()
		if call := <-calls; i == 0 {
			slow = call
		} else {
			call.answer <- ""
			<-done
		}
	}
	tr.wait()
	select {
	case slow.answer <- "late":
		t.Fatal("still waiting for an answer")
	default:
	}
	if tr.problem() == nil || tr.take() != nil || tr.problem() != nil {
		t.Fatal("reported more than the reason")
	}
}

func TestTranslatorNeverSendsSplitSecrets(t *testing.T) {
	long := strings.Repeat("Reading more files. ", 1+secretWindow/20)
	for _, tc := range []struct {
		lines []string
		sent  string
	}{
		{[]string{"Clean.", "パスワード:", `"exampleOnly"`, "Next to it."}, "Clean."},
		{[]string{"Clean.", "パスワード:", `"exampleOnly" ` + long}, "Clean."},
		{[]string{"Clean.", "Cookie:", "session=exampleOnly"}, "Clean.\n\nCookie:"},
		{[]string{"パスワード:", `"exampleOnly"`, long, "Far from it."}, "Far from it."},
	} {
		tr, calls, _ := startTranslator(t)
		for _, line := range tc.lines {
			tr.add(0, passage{agent: "a", text: line, paragraph: true})
		}
		tr.flush()
		tr.wait()
		close(calls)
		var sent []string
		for call := range calls {
			sent = append(sent, call.text)
		}
		if !slices.Equal(sent, []string{tc.sent}) {
			t.Errorf("%.40q: %.200q", tc.lines, sent)
		}
	}
}

// Another agent's reasoning can end the line of the first one early.
func TestTranslatorChecksSecretsPerStream(t *testing.T) {
	type said struct {
		stream int
		text   string
	}
	for _, lines := range [][]said{
		{{0, "Cookie: "}, {7, "Reading."}, {0, "session=exampleOnly"}},
		{{7, "Cookie: "}, {8, "Reading."}, {7, "session=exampleOnly"}},
		{{0, "ghp_0123456789"}, {7, "Reading."}, {0, "abcdefghijABCDEFGHIJ"}},
		{{0, "DB_PASS"}, {7, "Reading."}, {0, "WORD="}, {7, "Reading."}, {0, "exampleOnly"}},
		{{0, "See"}, {0, "ghp_0123456789"}, {7, "Reading."}, {0, "abcdefghijABCDEFGHIJ"}},
		{{0, "See"}, {0, "ghp_0123"}, {7, "Reading."}, {0, "456789abcd"}, {7, "Reading."}, {0, "efghijABCD"}},
		{{0, "Basic"}, {0, "ZGVt"}, {7, "Reading."}, {0, "bzpkdW1teQ=="}},
	} {
		tr, calls, _ := startTranslator(t)
		for _, l := range lines {
			tr.add(l.stream, passage{agent: "a", text: l.text, paragraph: true})
		}
		tr.flush()
		tr.wait()
		close(calls)
		var sent []string
		for call := range calls {
			sent = append(sent, call.text)
		}
		if all := strings.Join(sent, "\n"); !strings.Contains(all, "Reading.") || strings.Contains(all, lines[len(lines)-1].text) {
			t.Errorf("%+v: %q", lines, sent)
		}
	}
}

func TestLastBytes(t *testing.T) {
	for limit, want := range map[int]string{9: "abc|de|fg", 8: "bc|de|fg", 6: "|de|fg", 5: "de|fg", 4: "e|fg", 1: "g"} {
		if got := strings.Join(lastBytes([]string{"abc", "de", "fg"}, limit), "|"); got != want {
			t.Errorf("%d: %q", limit, got)
		}
	}
}

func TestTranslateRequest(t *testing.T) {
	var q host.Request
	var r host.Response
	var err error
	call := Client{API: fakeAPI(func(_ context.Context, got host.Request, _ host.Events) (host.Response, error) {
		q = got
		return r, err
	})}.translate("t", "/p", japanese())
	if _, got := call(t.Context(), "why"); !errors.Is(got, usecase.ErrChanged) || q.Op != host.Translate || q.Thread != "t" || q.Project != "/p" || q.Language != "ja" || *q.Value != "why" {
		t.Fatal(got, q)
	}
	r.Translation = &usecase.Translation{Text: "理由"}
	if text, got := call(t.Context(), "why"); text != "理由" || got != nil {
		t.Fatal(text, got)
	}
	err = errors.New("busy")
	if _, got := call(t.Context(), "why"); got != err {
		t.Fatal(got)
	}
	err = errors.New("unknown operation")
	if _, got := call(t.Context(), "why"); got != errOldServer {
		t.Fatal(got)
	}
}

// translatedTurn runs one turn in Japanese. The test sends its events and
// answers its translations, and gets everything printed so far from screen.
func translatedTurn(t *testing.T, run func(h host.Events, answer func(original, translation string), screen func() string)) (string, error) {
	t.Helper()
	var out syncBuffer
	screen := func() string {
		synctest.Wait()
		return withoutChrome(out.String())
	}
	calls := make(chan translationCall, 16)
	c := Client{ANSI: true, Interactive: true, Settings: japaneseSettings, Out: &out, Err: &out, Width: func() int { return 100 }}
	var reply strings.Builder
	c.API = fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Op == host.Translate {
			call := translationCall{*q.Value, make(chan string)}
			calls <- call
			text, err := call.reply(ctx)
			return host.Response{Translation: &usecase.Translation{Text: text}}, err
		}
		write := h.Text
		h.Text = func(s string) { reply.WriteString(s); write(s) }
		run(h, func(original, translation string) {
			t.Helper()
			call := <-calls
			if call.text != original {
				t.Errorf("translating %q, want %q", call.text, original)
			}
			call.answer <- translation
		}, screen)
		if reply.Len() == 0 {
			return host.Response{}, errors.New("failed")
		}
		turn := displayedTurn()
		turn.At.Thread, turn.Key, turn.Reply = "t", "k", agent.Result{Text: reply.String()}
		return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
	})
	q := host.Request{Op: host.Send, Submit: usecase.Submit{Project: "/p", Thread: "t", Key: "k", Provider: "claude", Model: "opus", Text: "go"}}
	_, err := c.call(t.Context(), q, false, &host.Events{Goal: func(notice, _ string, _ uint64) { out.Write([]byte("goal: " + notice + "\n")) }})
	return withoutChrome(out.String()), err
}

// chrome is the window title, the program status and the spinner row.
var chrome = regexp.MustCompile("\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|\\r?\x1b\\[2K(· [^\n\r\x1b]*)?")

func withoutChrome(s string) string { return chrome.ReplaceAllString(withoutSGR(s), "") }

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func bash(h host.Events, state activity.State) {
	h.Activity(activity.Event{Item: activity.Item{Number: 1, Kind: activity.Command, State: state}, Tool: "Bash", Input: "ls"})
}

// inOrder checks that s contains the parts one after another.
func inOrder(t *testing.T, s string, parts ...string) {
	t.Helper()
	rest := s
	for _, part := range parts {
		i := strings.Index(rest, part)
		if i < 0 {
			t.Fatalf("missing %q in order in\n%s", part, s)
		}
		rest = rest[i+len(part):]
	}
}

func TestTranslationPrintsBesideARunningTool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got, err := translatedTurn(t, func(h host.Events, answer func(string, string), screen func() string) {
			h.Thinking("Checking files.\n\nThen tests.\n\n")
			h.Narration("次にテストを読みます。\n\n")
			bash(h, activity.Running) // nothing waits for the translation
			if s := screen(); !strings.Contains(s, "ls") || strings.Contains(s, "Japanese") {
				t.Error(s)
			}
			answer("Checking files.\n\nThen tests.", "ファイルを確認します。\n\n次はテストです。")
			if s := screen(); !strings.Contains(s, "次はテストです。") {
				t.Error(s)
			}
			bash(h, activity.Completed)
			h.Thinking("Good.\n\n")
			h.Text("done\n")
		})
		if err != nil {
			t.Fatal(err)
		}
		inOrder(t, got,
			"💭 claude/opus · thinking\n  │ Checking files.\n  │\n  │ Then tests.\n  │\n  │ 次にテストを読みます。\n",
			"ls",
			"\n💭 claude/opus · thinking (Japanese)\n  │ ファイルを確認します。\n  │\n  │ 次はテストです。\n",
			"\n💭 claude/opus · thinking\n  │ Good.\n",
			"─\n\ndone\n")
	})
}

func TestReplyIsNeverSplitByNotices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got, err := translatedTurn(t, func(h host.Events, answer func(string, string), screen func() string) {
			h.Thinking("Why.\n\n")
			h.Text("| a |\n")
			answer("Why.", "理由。")
			h.Goal("Goal set", "", 1)
			h.Goal("Goal changed", "", 2)
			// A child finishes on its own, which does not end the reply.
			h.Text("| - |\n")
			h.Activity(activity.Event{Item: activity.Item{Number: 10001, Kind: activity.Delegate, State: activity.Completed}, Input: "codex: review"})
			h.Text("| b |\n\n")
			if s := screen(); strings.Contains(s, "理由。") || strings.Contains(s, "goal: ") {
				t.Error(s)
			}
			bash(h, activity.Running) // the reply pauses for another step
			if s := screen(); strings.Count(s, "理由。") != 1 || strings.Count(s, "goal: ") != 2 {
				t.Error(s)
			}
			h.Text("end")
			h.Goal("Goal updated", "", 3)
		})
		if err != nil {
			t.Fatal(err)
		}
		inOrder(t, got, "codex: review", "┌", "a", "b", "└", "goal: Goal set\n", "goal: Goal changed\n", "thinking (Japanese)\n  │ 理由。\n", "ls", "end", "goal: Goal updated")
		if strings.Count(got, "goal: ") != 3 {
			t.Fatal(got)
		}
	})
}

func TestTheReplyStaysLast(t *testing.T) {
	for _, ready := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			got, err := translatedTurn(t, func(h host.Events, answer func(string, string), screen func() string) {
				h.Thinking("Why.\n\n")
				h.Text("done\n")
				if ready { // otherwise the turn must not wait for it
					answer("Why.", "理由。")
					screen()
				}
			})
			if err != nil || !strings.Contains(got, "done") || strings.Contains(got, "Japanese") || time.Since(start) != 0 {
				t.Fatal(got, err, time.Since(start))
			}
		})
	}
}

func TestTranslationProblemIsShownOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got, err := translatedTurn(t, func(h host.Events, answer func(string, string), screen func() string) {
			for range 2 {
				h.Thinking("Why.\n\n")
				bash(h, activity.Running)
				answer("Why.", "")
				screen()
			}
			h.Thinking("More.\n\n") // no longer sent
			bash(h, activity.Running)
			screen()
		})
		if err == nil || strings.Count(got, "💭 Translation stopped\n  │ no answer\n") != 1 || strings.Contains(got, "Japanese") {
			t.Fatal(got, err)
		}
	})
}

func TestTranslationNeedsTheProject(t *testing.T) {
	// A new scratch project cannot have its own setting.
	for submit, want := range map[usecase.Submit]bool{{Thread: "t"}: false, {Scratch: true}: true} {
		synctest.Test(t, func(t *testing.T) {
			c := Client{ANSI: true, Settings: japaneseSettings, Out: io.Discard, Err: io.Discard, Width: func() int { return 80 }}
			var asked atomic.Bool
			c.API = fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
				if q.Op == host.Translate {
					asked.Store(true)
					return host.Response{}, errors.New("failed")
				}
				h.Thinking("Why.\n\n")
				bash(h, activity.Running)
				synctest.Wait()
				return host.Response{}, errors.New("failed")
			})
			submit.Key, submit.Provider, submit.Text = "k", "claude", "go"
			if _, err := c.call(t.Context(), host.Request{Op: host.Send, Submit: submit}, false, nil); err == nil || asked.Load() != want {
				t.Fatal(submit, asked.Load(), err)
			}
		})
	}
}

func TestChildReasoningIsTranslated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got, err := translatedTurn(t, func(h host.Events, answer func(string, string), screen func() string) {
			h.Activity(activity.Event{Parent: 1, Agent: "codex/gpt", Tool: "thinking", Output: "Reading.", Delta: true})
			bash(h, activity.Running)
			answer("Reading.", "読んでいます。")
			screen()
			h.Text("ok\n")
		})
		if err != nil {
			t.Fatal(err)
		}
		inOrder(t, got, "codex/gpt · Reading.\n", "\n💭 codex/gpt · thinking (Japanese)\n  │ 読んでいます。\n", "ok")
	})
}

func TestLockEventsKeepsEveryHandler(t *testing.T) {
	var mu sync.Mutex
	var got []string
	record := func(name string) {
		if mu.TryLock() {
			t.Error(name, "ran without the lock")
		}
		got = append(got, name)
	}
	h := lockEvents(host.Events{
		Started:   func(string, string) { record("started") },
		Text:      func(string) { record("text") },
		Thinking:  func(string) { record("thinking") },
		Narration: func(string) { record("narration") },
		Goal:      func(string, string, uint64) { record("goal") },
		Activity:  func(activity.Event) { record("activity") },
		Confirm:   func(context.Context, agent.Approval) agent.Decision { record("confirm"); return agent.Decision{} },
		Input:     func(context.Context, agent.Question) []string { record("input"); return nil },
	}, &mu)
	h.Started("", "")
	h.Text("")
	h.Thinking("")
	h.Narration("")
	h.Goal("", "", 0)
	h.Activity(activity.Event{})
	h.Confirm(t.Context(), agent.Approval{})
	h.Input(t.Context(), agent.Question{})
	if strings.Join(got, " ") != "started text thinking narration goal activity confirm input" {
		t.Fatal(got)
	}
	if h := lockEvents(host.Events{}, &mu); h.Text != nil || h.Confirm != nil {
		t.Fatal("added a handler")
	}
}
