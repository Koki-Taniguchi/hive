package terminal

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestTerminalPopupSlashMentionAndAt(t *testing.T) {
	c := Client{Capabilities: func(p string) agent.Capabilities { return agent.Capabilities{Plan: p == "claude"} }}
	files := func(string) []string {
		return []string{"README.md", "cmd/hive/main.go", "internal/terminal/popup.go", "internal/terminal/repl.go"}
	}

	// Empty or multiline produces no popup.
	if p := c.popup(dialogue{provider: "claude"}, "", files); len(p.Items) != 0 {
		t.Fatal(p)
	}
	if p := c.popup(dialogue{provider: "claude"}, "/model\n", files); len(p.Items) != 0 {
		t.Fatal(p)
	}

	// Slash command popup respects plan capability and supports substring fallback.
	p := c.popup(dialogue{provider: "claude"}, "/pl", files)
	if len(p.Items) != 1 || p.Items[0].Label != "/plan" || p.Items[0].Submit {
		t.Fatalf("claude /pl = %+v", p)
	}
	p = c.popup(dialogue{provider: "claude"}, "/plan", files)
	if len(p.Items) != 0 {
		t.Fatalf("exact single match should close popup: %+v", p)
	}
	p = c.popup(dialogue{provider: "claude"}, "/state", files)
	if len(p.Items) != 1 || p.Items[0].Label != "/undo-state" {
		t.Fatalf("substring fallback /state = %+v", p)
	}
	p = c.popup(dialogue{provider: "pi"}, "/pl", files)
	if len(p.Items) != 0 {
		t.Fatalf("pi /pl = %+v", p)
	}

	// /mention fuzzy file search.
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/mention main", files)
	if len(p.Items) != 1 || p.Items[0].Label != "cmd/hive/main.go" || !p.Items[0].Submit {
		t.Fatalf("/mention main = %+v", p)
	}
	if p := c.popup(dialogue{dir: "/repo"}, "/mention --show", files); len(p.Items) != 0 {
		t.Fatalf("flag should not trigger file popup: %+v", p)
	}

	// @ popup returns both delegates and workspace files.
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "確認して @", files)
	var labels []string
	for _, it := range p.Items {
		labels = append(labels, it.Label)
	}
	if !slices.Contains(labels, "@claude") || !slices.Contains(labels, "@cmd/hive/main.go") {
		t.Fatalf("@ popup labels = %v", labels)
	}
	if p.Start != len([]rune("確認して ")) {
		t.Fatalf("unexpected wordStart: %d", p.Start)
	}

	// A file name never starts a local command.
	if p := c.popup(dialogue{dir: "/repo"}, "@pwd", func(string) []string { return []string{"!pwd"} }); len(p.Items) != 1 || p.Items[0].Insert != "./!pwd " {
		t.Fatal(p)
	}

	// Plain text returns no popup.
	if p := c.popup(dialogue{dir: "/repo"}, "hello world", files); len(p.Items) != 0 {
		t.Fatal(p)
	}

	// Limit truncation in filterWorkspaceFiles.
	if got := filterWorkspaceFiles(files(""), "", 2); len(got) != 2 {
		t.Fatalf("expected 2, got %v", got)
	}

	// Slash command option popups (1st arg, multi-arg, flag values, and workspace file flags).
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team ", files)
	if len(p.Items) != 4 || p.Title != "/team options" {
		t.Fatalf("/team options = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team use ", files)
	if len(p.Items) < 6 || !p.Items[0].Submit {
		t.Fatalf("/team use = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team set ", files)
	if len(p.Items) < 8 || p.Items[0].Submit {
		t.Fatalf("/team set = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team set pl", files)
	if len(p.Items) != 1 || p.Items[0].Label != "planner" || p.Items[0].Submit {
		t.Fatalf("/team set pl = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team set planner ", files)
	if len(p.Items) < 5 {
		t.Fatalf("/team set planner = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team set coding ", files)
	if len(p.Items) < 5 {
		t.Fatalf("/team set coding = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/team set coding claude/opus ", files)
	if len(p.Items) != 5 || p.Items[0].Label != "low" {
		t.Fatalf("/team set effort = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/compact auto ", files)
	if len(p.Items) != 2 {
		t.Fatalf("/compact auto = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/memory import ", files)
	if len(p.Items) != 4 {
		t.Fatalf("/memory import = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/permissions ", files)
	if len(p.Items) == 0 {
		t.Fatalf("/permissions options empty")
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/diff --source ", files)
	if len(p.Items) != 4 || p.Items[0].Label != "working" {
		t.Fatalf("/diff --source = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/diff --path main", files)
	if len(p.Items) != 1 || p.Items[0].Label != "cmd/hive/main.go" {
		t.Fatalf("/diff --path = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/diff --source working --", files)
	if len(p.Items) != len(diffFlagDocs) {
		t.Fatalf("/diff repeated flags = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/usage --provider ", files)
	if len(p.Items) != 4 {
		t.Fatalf("/usage --provider = %+v", p)
	}
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/usage --all --", files)
	if len(p.Items) == 0 {
		t.Fatalf("/usage repeated flags empty")
	}
	// Substring fallback on options (e.g. "astra" inside "codex/gpt-6.3-astra").
	p = c.popup(dialogue{dir: "/repo", provider: "codex"}, "/model astra", files)
	if len(p.Items) != 2 || p.Items[0].Label != "codex/gpt-6.3-astra" || p.Items[1].Label != "codex/gpt-6.2-astra" {
		t.Fatalf("/model astra = %+v", p)
	}
	// Unknown command or non-option context returns empty popup.
	if p := c.popup(dialogue{dir: "/repo"}, "/unknown foo", files); len(p.Items) != 0 {
		t.Fatalf("unknown cmd option popup = %+v", p)
	}
}

func TestREPLPopupCachesWorkspaceFileList(t *testing.T) {
	var out, errOut bytes.Buffer
	listCalls := 0
	c := Client{
		Projects:    fixtureProjects{},
		Files:       localFiles(fixtureFile),
		ListFiles:   func(string) []string { listCalls++; return []string{"a.go", "b.go"} },
		API:         fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) { return host.Response{}, nil }),
		ANSI:        true,
		Interactive: true,
		// Type "/mention a" -> popup selects "a.go" on Enter -> attaches a.go; then "/ex" + Enter -> exits.
		In:    strings.NewReader("/mention a\r/ex\r"),
		Out:   &out,
		Err:   &errOut,
		Raw:   func() (func(), error) { return func() {}, nil },
		Width: func() int { return 80 },
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}
	if listCalls != 1 {
		t.Fatalf("expected 1 cached ListFiles call, got %d", listCalls)
	}
	if !strings.Contains(out.String(), "Attached #1  a.go") {
		t.Fatalf("expected attachment confirmation in %q", out.String())
	}
}
