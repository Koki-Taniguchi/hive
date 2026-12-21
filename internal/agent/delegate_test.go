package agent

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestDelegateEffortIsProviderSpecific(t *testing.T) {
	const targets = "codex/latest,claude/fable"
	req := ToolInput{Task: "check", Target: "codex/latest", Effort: "ultra"}
	if !req.CanDelegate(targets) {
		t.Fatal(req)
	}
	req.Target = "claude/fable"
	if req.CanDelegate(targets) {
		t.Fatal(req)
	}
}

func TestDelegationTargets(t *testing.T) {
	for line, want := range map[string]string{
		"please @claude, review this @claude":  "claude",
		"@opus と @codex/gpt-5.4 で見て":           "claude/opus,codex/gpt-5.4",
		"ask @sonnet、 @haiku： @agy @pi @codex": "claude/sonnet,claude/haiku,agy,pi",
		"@pi/X_2.3":               "pi/X_2.3",
		"@codex @claude @agy @pi": "codex,claude,agy,pi",
		"me@pi @AGENTS.md @claude/secret.md @codex/../keys @pi/ @pi/-flag @pi/. @pi/a+b @pi/漢 @pi/x/y @unknown": "",
		"@pi/" + strings.Repeat("a", 100): "pi/" + strings.Repeat("a", 100),
		"@pi/" + strings.Repeat("a", 101): "",
	} {
		if got := Targets(line); got != want {
			t.Fatal(line, got, want)
		}
	}
	a := ToolInput{Target: "claude", Task: strings.Repeat("a", 16384)}
	if !a.CanDelegate("codex,claude") || a.CanDelegate("claude/opus") {
		t.Fatal("authorization")
	}
	a.Task += "b"
	if a.CanDelegate("claude") {
		t.Fatal("size")
	}
	a.Task = " \t"
	if a.CanDelegate("claude") {
		t.Fatal("empty task")
	}
	a.Target, a.Task = "", "hello"
	if a.CanDelegate("") {
		t.Fatal("missing target")
	}
	if (ToolInput{}).CanWait() || (ToolInput{Threads: []string{" "}}).CanWait() || (ToolInput{Threads: make([]string, 9)}).CanWait() {
		t.Fatal("invalid CanWait accepted")
	}
	if !(ToolInput{Threads: []string{"child-1", "child-2"}}).CanWait() {
		t.Fatal("valid CanWait rejected")
	}
}
func TestNoImplicitDelegationProperty(t *testing.T) {
	testprop.Config{Cases: 100}.Check(t, func(s string) bool { return Targets(strings.ReplaceAll(s, "@", "")) == "" })
}

func TestOnlyExplicitMentionsSelectTargets(t *testing.T) {
	if got := Targets("xpi xclaude xcodex xagy"); got != "" {
		t.Fatal(got)
	}
}

func TestIgnoredMentionsCannotHideNextTarget(t *testing.T) {
	for _, ignored := range []string{"@missing", "@pi/.", "@claude/private.md", "@codex/"} {
		if got := Targets(ignored + " @agy/AZaz09"); got != "agy/AZaz09" {
			t.Fatal(ignored, got)
		}
	}
}
