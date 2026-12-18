package terminal

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestComposerPromptAndFooter(t *testing.T) {
	c := Client{ANSI: true}
	if got := (Client{}).composerPrompt(dialogue{}); got != "› " {
		t.Fatalf("plain prompt = %q", got)
	}
	if got := c.composerPrompt(dialogue{access: permissionChoice{plan: true}}); !strings.Contains(got, "plan › ") {
		t.Fatalf("plan prompt = %q", got)
	}
	if got := c.composerPrompt(dialogue{}); !strings.Contains(got, "› ") {
		t.Fatalf("ansi prompt = %q", got)
	}

	batch, err := (mention.Batch{}).Attach(context.Background(), localFiles(fixtureFile), "/repo", "a.go")
	if err != nil {
		t.Fatal(err)
	}
	var info statusSummary
	info.observeThread(domain.Thread{Workspace: domain.Workspace{Branch: "feat/ui"}})
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(90)), Capacity: new(int64(100))}}})

	d := dialogue{
		id:       "th1",
		dir:      "/work/hive",
		provider: "claude",
		model:    "opus",
		access:   permissionChoice{next: policy.AcceptEdits},
		share:    true,
		global:   true,
		files:    batch,
		busy:     "queue",
	}
	wide := c.composerFooter(d, info, 2, 160)
	for _, want := range []string{"claude/opus", "acceptEdits", "th1", "⎇ feat/ui", "ctx 90%", "+メモ", "+全体メモ", "+添付1", "下書き2", "busy=queue", "/ コマンド"} {
		if !strings.Contains(wide, want) {
			t.Errorf("wide footer missing %q in %q", want, wide)
		}
	}
	if !strings.Contains(wide, "\033[31mctx 90%") {
		t.Errorf("expected red high context usage in %q", wide)
	}

	// Medium context (yellow) and low context (dim) and worktree/scratch/dir variants.
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(70)), Capacity: new(int64(100))}}})
	med := c.composerFooter(dialogue{provider: "codex", worktree: true, busy: "reject"}, info, 0, 120)
	if !strings.Contains(med, "worktree") || !strings.Contains(med, "\033[33mctx 70%") {
		t.Fatalf("med footer = %q", med)
	}
	info.observeTurn(domain.Turn{Reply: agent.Result{Usage: agent.Usage{Context: new(int64(20)), Capacity: new(int64(100))}}})
	low := c.composerFooter(dialogue{provider: "pi", scratch: true, busy: "reject"}, info, 0, 120)
	if !strings.Contains(low, "scratch") || !strings.Contains(low, "\033[2mctx 20%") {
		t.Fatalf("low footer = %q", low)
	}
	narrow := c.composerFooter(dialogue{provider: "agy", dir: "/work/my-long-project-name", busy: "reject"}, statusSummary{}, 0, 20)
	if lineinput.VisibleWidth(narrow) > 20 {
		t.Fatalf("narrow footer exceeded width: %d (%q)", lineinput.VisibleWidth(narrow), narrow)
	}
	if got := truncateANSI("hello", 20); got != "hello" {
		t.Fatalf("got %q", got)
	}
	if got := truncateANSI("\033[32mhello world\033[0m", 5); got != "\033[32mhello\033[0m" {
		t.Fatalf("got %q", got)
	}
}

func TestEditorChromePlaceholderAndFooter(t *testing.T) {
	var out bytes.Buffer
	ed := &lineinput.Editor{
		Reader:      lineinput.New(strings.NewReader("hi\r"), &out),
		Out:         &out,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 40 },
		ANSI:        true,
		Chrome:      true,
		Placeholder: "依頼を入力してください（長いプレースホルダー文字列）",
		Footer:      func(w int) string { return "codex · main" },
	}
	got, err := ed.Edit(context.Background(), "› ")
	if err != nil || got != "hi" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.Contains(out.String(), strings.Repeat("─", 40)) || !strings.Contains(out.String(), "codex · main") || !strings.Contains(out.String(), "依頼を入力") {
		t.Fatalf("missing composer chrome/footer/placeholder in %q", out.String())
	}

	// Non-ANSI chrome + placeholder.
	out.Reset()
	ed2 := &lineinput.Editor{
		Reader:      lineinput.New(strings.NewReader("\x04"), &out),
		Out:         &out,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 30 },
		ANSI:        false,
		Chrome:      true,
		Placeholder: "hint",
	}
	if _, err := ed2.Edit(context.Background(), "› "); err == nil {
		t.Fatal("expected EOF")
	}
	if !strings.Contains(out.String(), "hint") || !strings.Contains(out.String(), strings.Repeat("─", 30)) {
		t.Fatalf("missing plain chrome/placeholder: %q", out.String())
	}
}
