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

	// Plain text returns no popup.
	if p := c.popup(dialogue{dir: "/repo"}, "hello world", files); len(p.Items) != 0 {
		t.Fatal(p)
	}

	// Limit truncation in filterWorkspaceFiles.
	if got := filterWorkspaceFiles(files(""), "", 2); len(got) != 2 {
		t.Fatalf("expected 2, got %v", got)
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
