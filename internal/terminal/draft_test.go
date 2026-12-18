package terminal

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDraftLifecycleWithAttachmentsAndLimits(t *testing.T) {
	var out, errOut bytes.Buffer
	c := Client{ANSI: true, Out: &out, Err: &errOut}
	var box draftBox
	d := dialogue{dir: "/repo", provider: "codex"}

	// Empty list shows help.
	if _, err := c.handleDraft(&d, &box, "", false); err != nil || !strings.Contains(out.String(), "No saved drafts") {
		t.Fatalf("empty list: err=%v out=%q", err, out.String())
	}
	// Error paths.
	for _, bad := range []string{"list extra", "save", "pop", "pop 0", "pop abc", "drop", "drop 1", "drop abc", "unknown"} {
		if _, err := c.handleDraft(&d, &box, bad, false); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}

	// Save with attachment, list, and pop in cooked mode.
	batch, err := (mention.Batch{}).Attach(context.Background(), localFiles(fixtureFile), "/repo", "a.go")
	if err != nil {
		t.Fatal(err)
	}
	d.files = batch
	out.Reset()
	longBody := strings.Repeat("あ", 70)
	if _, err := c.handleDraft(&d, &box, "save "+longBody, false); err != nil || !d.files.Empty() || !strings.Contains(out.String(), "with 1 attachments") {
		t.Fatalf("save with attachment: err=%v files=%d out=%q", err, d.files.Len(), out.String())
	}
	if _, err := c.handleDraft(&d, &box, "save second draft", false); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := c.handleDraft(&d, &box, "list", false); err != nil || !strings.Contains(out.String(), "+1 files") || !strings.Contains(out.String(), "…") {
		t.Fatalf("list: err=%v out=%q", err, out.String())
	}
	// Drop #2 and pop #1 in cooked mode.
	out.Reset()
	if _, err := c.handleDraft(&d, &box, "drop 2", false); err != nil || !strings.Contains(out.String(), "Dropped draft #2") {
		t.Fatalf("drop: err=%v out=%q", err, out.String())
	}
	out.Reset()
	if restored, err := c.handleDraft(&d, &box, "pop 1", false); err != nil || restored != "" || d.files.Len() != 1 || !strings.Contains(out.String(), "Restored draft:") {
		t.Fatalf("cooked pop: restored=%q err=%v files=%d out=%q", restored, err, d.files.Len(), out.String())
	}
	// Pop out of range when non-empty.
	if _, err := c.handleDraft(&d, &box, "save one", false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.handleDraft(&d, &box, "pop 9", false); err == nil {
		t.Fatal("expected out of range error")
	}
	// Cap at maxDrafts.
	for i := len(box.items); i < maxDrafts; i++ {
		if _, err := box.save(fmt.Sprintf("item-%d", i), mention.Batch{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := box.save("overflow", mention.Batch{}); err == nil {
		t.Fatal("expected overflow error")
	}
}

func TestREPLDraftPopAndResumedPromptHistory(t *testing.T) {
	var out, errOut bytes.Buffer
	var sent []string
	th := domain.Thread{ID: "t1", Title: "work", Project: "/repo", Target: policy.Target{Provider: "codex"}}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{
				Thread: th,
				Turns:  []domain.Turn{{Key: "k0", Prompt: "previous question", Status: domain.Completed, At: policy.Anchor{Thread: "t1", Target: th.Target}}},
			}}, nil
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Send:
			sent = append(sent, q.Submit.Text)
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Prompt: q.Submit.Text,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: "t1", Target: th.Target},
					Reply:  agent.Result{Text: "# Title\n> quote\n```go\nfmt.Println()\n```"},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	// 1) Press Up -> recalls "previous question" loaded from resumed thread, Enter
	// 2) /draft save hello, /draft pop -> pre-fills "hello", type " world" + Enter
	// 3) /draft bad (error), /resume t1 (also loads prompts), /exit
	seq := "\x1b[A\r" + "/draft save hello\r" + "/draft pop\r" + " world\r" + "/draft bad\r" + "/resume t1\r" + "/exit\r"
	c := Client{
		Projects:    fixtureProjects{},
		API:         api,
		ANSI:        true,
		Interactive: true,
		In:          strings.NewReader(seq),
		Out:         &out,
		Err:         &errOut,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 80 },
	}
	in := lineinput.New(c.In, c.Err)
	initial := launch{dir: "/repo", provider: "codex", resume: true, selected: th}
	if err := c.repl(context.Background(), initial, in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent, []string{"previous question", "hello world"}) {
		t.Fatalf("sent = %v", sent)
	}
	if !strings.Contains(out.String(), "\033[1;4;36mTitle") || !strings.Contains(out.String(), "fmt.Println()") {
		t.Fatalf("expected styled markdown in output: %q", out.String())
	}
}
