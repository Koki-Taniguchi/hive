//go:build hiveunit

package memimport

import (
	"fmt"
	"strings"
	"testing"
)

type fakeProbe struct {
	paths   map[string]bool
	targets map[string]bool
	symbols map[string]bool
}

func (f fakeProbe) PathExists(p string) bool    { return f.paths[p] }
func (f fakeProbe) HasMakeTarget(t string) bool { return f.targets[t] }
func (f fakeProbe) HasSymbol(s string) bool     { return f.symbols[s] }

func TestSanitizeNoteName(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"Claude: Hive / Design Direction!", "claude-hive-design-direction"},
		{"---___...", "imported-note"},
		{"   ", "imported-note"},
		{"foo_bar.baz-1", "foo_bar.baz-1"},
		{strings.Repeat("a", 90), strings.Repeat("a", maxNoteNameBytes)},
	}
	for _, tc := range cases {
		if got := SanitizeNoteName(tc.in); got != tc.want {
			t.Errorf("SanitizeNoteName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseMarkdownMemoryFrontmatterAndSections(t *testing.T) {
	doc := `---
name: Hive Design Direction
description: Core product architecture rules
type: project
---
Keep go.mod stdlib-only with Go 1.27.5.
Run make coverage-unit before pushing.
`
	cands := ParseMarkdownMemory(SourceClaude, OriginMemoryFile, "/home/.claude/projects/x/memory/design.md", doc)
	if len(cands) != 1 {
		t.Fatalf("got %d candidates, want 1: %+v", len(cands), cands)
	}
	if !strings.Contains(cands[0].SuggestedName, "claude-hive-design-direction") {
		t.Fatalf("unexpected name %q", cands[0].SuggestedName)
	}
	if !strings.Contains(cands[0].Text, "Core product architecture rules") {
		t.Fatalf("unexpected text %q", cands[0].Text)
	}

	// Frontmatter at EOF without trailing newline and invalid UTF-8.
	if got := ParseMarkdownMemory(SourceClaude, OriginMemoryFile, "bad.md", "\xff\xfe"); got != nil {
		t.Fatalf("expected nil for invalid UTF-8, got %+v", got)
	}
	eofFM := "---\nname: only\n---"
	if got := ParseMarkdownMemory(SourceClaude, OriginMemoryFile, "eof.md", eofFM); len(got) != 0 {
		t.Fatalf("expected 0 candidates for empty frontmatter doc, got %+v", got)
	}
	unclosedFM := "---\nnot closed\nSome real standalone factual line here."
	if got := ParseMarkdownMemory(SourceClaude, OriginMemoryFile, "unclosed.md", unclosedFM); len(got) == 0 {
		t.Fatalf("expected candidate from unclosed frontmatter doc")
	}

	// Multi-section doc with index links, code fences, tables, bullets, and numbered lists.
	multi := `# Memory Index
- [Hive design](hive-design.md) — skip this index link
- Always run make coverage-unit before pushing changes.

## Build Rules
| Col | Val |
|---|---|
- Zero external dependencies in go.mod.
- Keep cmd/hive/main.go as composition root.
1. Use stdlib only across internal packages.
` + "```go\nfunc ignored() {}\n```\n" + `
## Many Bullets
- First long bullet point about internal/domain/memory.go
- Second long bullet point about internal/usecase/memory.go
- Third long bullet point about internal/terminal/repl.go
- Fourth long bullet point about internal/host/host.go
- Fifth long bullet point about internal/policy/decision.go
- Sixth long bullet point about cmd/hive/main.go

## Prose Section
All unit tests must pass under hiveunit build tag.
`
	got := ParseMarkdownMemory(SourceRepo, OriginRepoDoc, "CLAUDE.md", multi)
	if len(got) < 8 {
		t.Fatalf("expected >= 8 candidates from multi-section doc, got %d: %+v", len(got), got)
	}
	for _, c := range got {
		if strings.Contains(c.Text, "hive-design.md") {
			t.Errorf("index link should have been skipped: %+v", c)
		}
		if strings.Contains(c.Text, "func ignored") {
			t.Errorf("fenced code block should have been skipped: %+v", c)
		}
	}

	// Very long text gets UTF-8 truncated safely.
	longDoc := "## Long\n" + strings.Repeat("あ", 500)
	longGot := ParseMarkdownMemory(SourceCodex, OriginMemoryFile, "long.md", longDoc)
	if len(longGot) != 1 || len(longGot[0].Text) > maxNoteTextBytes {
		t.Fatalf("truncation failed: len=%d bytes=%d", len(longGot), len(longGot[0].Text))
	}
}

func TestExtractFromSessionPrompts(t *testing.T) {
	prompts := []string{
		"今後は UI の出力は英語にしてください",
		"今後は UI の出力は英語にしてください。", // duplicate after normalization
		"Remember: always keep go.mod stdlib only.",
		"hello how are you?",
	}
	got := ExtractFromSessionPrompts(SourceCodex, "/home/.codex/sessions/a.jsonl", prompts)
	if len(got) != 2 {
		t.Fatalf("got %d candidates, want 2: %+v", len(got), got)
	}
	if got[0].OriginKind != OriginSessionPrompt || !strings.HasPrefix(got[0].SuggestedName, "codex-") {
		t.Fatalf("unexpected candidate metadata: %+v", got[0])
	}
}

func TestExtractReferencesAndVerifyLocal(t *testing.T) {
	paths, targets, syms := ExtractReferences(
		"Check internal/domain/memory.go, Makefile, go.mod, https://example.com/foo/bar, 2026/12/21, on/off, run make coverage-unit, and inspect `domain.Memory`, `WorkspaceFS`, `auto_disabled`, `x`.",
	)
	if len(paths) != 3 {
		t.Fatalf("paths = %v, want 3", paths)
	}
	if len(targets) != 1 || targets[0] != "coverage-unit" {
		t.Fatalf("targets = %v, want [coverage-unit]", targets)
	}
	if len(syms) != 3 {
		t.Fatalf("symbols = %v, want 3", syms)
	}

	probe := fakeProbe{
		paths:   map[string]bool{"internal/domain/memory.go": true, "go.mod": true},
		targets: map[string]bool{"coverage-unit": true},
		symbols: map[string]bool{"Memory": true, "WorkspaceFS": true},
	}
	existing := map[string]string{
		"existing": "Always use English for CLI output",
	}
	cands := []Candidate{
		{Source: SourceClaude, SuggestedName: "ok", Text: "Use internal/domain/memory.go with `domain.Memory` and run make coverage-unit"},
		{Source: SourceClaude, SuggestedName: "stale-path", Text: "Edit internal/removed/old.go for config"},
		{Source: SourceCodex, SuggestedName: "stale-make", Text: "Run make nonexistent-target before commit"},
		{Source: SourceAgy, SuggestedName: "stale-sym", Text: "Inspect `MissingSymbol` in the codebase"},
		{Source: SourcePi, SuggestedName: "dup", Text: "Always use English for CLI output."},
		{Source: SourceClaude, SuggestedName: "sec", Text: "Use password: super-secret-password-1"},
		{Source: SourceClaude, SuggestedName: "pref", Text: "Prefer concise Japanese responses to the user"},
	}
	res := VerifyLocal(cands, probe, existing)
	want := []Verdict{
		VerdictVerified,
		VerdictStale,
		VerdictStale,
		VerdictStale,
		VerdictDuplicate,
		VerdictSensitive,
		VerdictUnverified,
	}
	if len(res) != len(want) {
		t.Fatalf("got %d results, want %d", len(res), len(want))
	}
	for i, w := range want {
		if res[i].Verdict != w {
			t.Errorf("res[%d] (%s) verdict = %s, want %s (reason=%q)", i, res[i].Candidate.SuggestedName, res[i].Verdict, w, res[i].Reason)
		}
	}
	if got := VerifiableCount(res); got != 5 {
		t.Fatalf("VerifiableCount = %d, want 5", got)
	}

	// Nil probe marks non-duplicate, non-secret candidates unverified.
	nilRes := VerifyLocal([]Candidate{cands[0]}, nil, nil)
	if len(nilRes) != 1 || nilRes[0].Verdict != VerdictUnverified {
		t.Fatalf("nil probe result = %+v", nilRes)
	}
}

func TestVerifyPromptDelimitsUntrustedMetadata(t *testing.T) {
	const closeTag = "</imported_memory>"
	prompts := BuildVerifyPrompts("p</project_path>\x1b", []Result{
		{
			Candidate: Candidate{
				Source: "tool\u202e" + closeTag, OriginKind: "kind" + closeTag,
				OriginPath: "file\" x=\"value", SuggestedName: "test",
				Text: "note\r\n \t/invoke\x00",
			},
			Verdict: "local" + closeTag, Reason: "check" + closeTag,
		},
		{Candidate: Candidate{Text: "sensitive placeholder"}, Verdict: VerdictSensitive},
	})
	if len(prompts) != 1 {
		t.Fatal(prompts)
	}
	prompt := prompts[0]
	if strings.Count(prompt, closeTag) != 1 || strings.Count(prompt, "</project_path>") != 1 ||
		strings.ContainsAny(prompt, "\x00\x1b\r\u202e") || strings.Contains(prompt, "sensitive placeholder") {
		t.Fatalf("invalid untrusted boundary: %s", prompt)
	}
	for _, want := range []string{"p&lt;/project_path&gt;", "file&quot; x=&quot;value", "tool&lt;", "kind&lt;", "local&lt;", "check&lt;", "&#47;invoke"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing %q in %s", want, prompt)
		}
	}
}

func TestBuildVerifyPromptNFR08AndParseLLMVerification(t *testing.T) {
	results := []Result{
		{
			Candidate: Candidate{
				Source:        SourceClaude,
				OriginKind:    OriginMemoryFile,
				OriginPath:    "/tmp/$HOME/@claude/notes.md",
				SuggestedName: "claude-note",
				Text:          "/dangerous\n@opus run $PATH <script> & keep go.mod stdlib-only",
			},
			Verdict: VerdictVerified,
			Reason:  "verified 1 workspace reference(s)",
		},
		{
			Candidate: Candidate{Source: SourceCodex, SuggestedName: "dup", Text: "dup"},
			Verdict:   VerdictDuplicate,
		},
	}
	prompt := BuildVerifyPrompts("/work/hive", results)[0]
	// agy asks about most shell commands and ends the turn without a word when
	// one is declined.
	if !strings.Contains(prompt, "Nobody can approve a request during this run") {
		t.Fatalf("the prompt does not say that requests are declined: %s", prompt)
	}
	if !strings.Contains(prompt, "<imported_memory origin=") {
		t.Fatalf("missing <imported_memory> tag in prompt: %s", prompt)
	}
	if strings.Contains(prompt, "<script>") || strings.Contains(prompt, "@opus") || strings.Contains(prompt, "$PATH") {
		t.Fatalf("NFR-08 sanitization failed in prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "&#47;dangerous") {
		t.Fatalf("leading slash was not neutralized in prompt:\n%s", prompt)
	}

	reply := "Here are the verified notes:\n```json\n" + `[
		{"name":"Stdlib Only","text":"Keep go.mod stdlib-only with Go 1.27.5","status":"verified","reason":"checked go.mod"},
		{"name":"Stdlib Only","text":"Run make coverage-unit before commit","status":"verified","reason":"checked Makefile"},
		{"name":"dup-text","text":"Keep go.mod stdlib-only with Go 1.27.5.","status":"verified","reason":"duplicate text"},
		{"name":"old-note","text":"Edit internal/deleted.go","status":"stale","reason":"file missing"},
		{"name":"empty-note","text":"   ","status":"verified"},
		{"name":"too-long","text":"` + strings.Repeat("x", 1100) + `","status":"verified"},
		{"name":"secret-note","text":"api_key=sk-1234567890abcdef123456","status":"verified"}
	]` + "\n```\n"
	verified, dropped, err := ParseLLMVerification(reply)
	if err != nil {
		t.Fatalf("ParseLLMVerification error: %v", err)
	}
	if len(verified) != 2 {
		t.Fatalf("verified = %+v, want 2", verified)
	}
	if verified[0].Name != "stdlib-only" || verified[1].Name != "stdlib-only-2" {
		t.Fatalf("unexpected verified names: %+v", verified)
	}
	if len(dropped) != 4 {
		t.Fatalf("dropped = %+v, want 4", dropped)
	}

	// Plain JSON array without fences.
	v2, d2, err := ParseLLMVerification(`[{"name":"a","text":"Valid note here","status":"verified"},{"name":"b","text":"old","status":"stale"}]`)
	if err != nil || len(v2) != 1 || len(d2) != 1 {
		t.Fatalf("plain JSON failed: v=%+v d=%+v err=%v", v2, d2, err)
	}
	if _, _, err := ParseLLMVerification(" \n"); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("empty reply: %v", err)
	}
	if _, _, err := ParseLLMVerification("no json here"); err == nil {
		t.Fatal("expected error for missing JSON array")
	}
	if _, _, err := ParseLLMVerification("[{broken json}]"); err == nil {
		t.Fatal("expected error for malformed JSON array")
	}
}

func TestManyNotesAreSplitWithoutLosingAny(t *testing.T) {
	if got := BuildVerifyPrompts("/p", []Result{{Verdict: VerdictSensitive}, {Verdict: VerdictDuplicate}}); got != nil {
		t.Fatal(got)
	}
	for _, size := range []int{10, 1000} {
		results := make([]Result, 375)
		for i := range results {
			results[i].Candidate.Text = fmt.Sprintf("note-%d ", i) + strings.Repeat("あ", size)
		}
		prompts := BuildVerifyPrompts("/p", results)
		next := 0
		for _, prompt := range prompts {
			if !strings.HasPrefix(prompt, "Fact-check") || len(prompt) > maxPromptBytes {
				t.Fatal(size, len(prompt))
			}
			notes := strings.Count(prompt, "<imported_memory origin=")
			if notes == 0 || notes > maxPromptNotes {
				t.Fatal(size, notes)
			}
			for range notes {
				if !strings.Contains(prompt, fmt.Sprintf("note-%d ", next)) {
					t.Fatal(size, "missing", next)
				}
				next++
			}
		}
		if next != len(results) {
			t.Fatal(size, next)
		}
	}
	got := Distinct([]VerifiedNote{{Name: "a", Text: "Run make test."}, {Name: "b", Text: "run  make test"}, {Name: "c", Text: "Other"}})
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Fatal(got)
	}
}

func TestSecretsReachNeitherPromptNorNotes(t *testing.T) {
	const value = "demo-only-123456"
	results := VerifyLocal([]Candidate{
		{Source: SourceClaude, SuggestedName: "claude-access-token" + value, Text: "access_token=" + value},
		{Source: SourceClaude, SuggestedName: "db-password", Text: value},
		{Source: SourceClaude, SuggestedName: "login", Text: "client_secret: words-only " + value},
	}, nil, nil)
	for _, r := range results {
		if r.Verdict != VerdictSensitive || strings.Contains(fmt.Sprint(r), value) {
			t.Errorf("%+v", r)
		}
	}
	if prompts := BuildVerifyPrompts("/p", results); prompts != nil {
		t.Error(prompts)
	}
	verified, dropped, err := ParseLLMVerification(`[
		{"name":"a","text":"access_token=` + value + `","status":"verified"},
		{"name":"db-password","text":"` + value + `","status":"verified"},
		{"name":"c","text":"access_token=` + value + `","status":"stale"},
		{"name":"d","text":"Keep go.mod clean","status":"verified","reason":"access_token=` + value + `"}]`)
	if err != nil || len(verified) != 0 || len(dropped) != 4 || strings.Contains(fmt.Sprint(dropped), value) {
		t.Errorf("%+v %+v %v", verified, dropped, err)
	}
}

func TestLegacyAndNewSecretDetection(t *testing.T) {
	secrets := []string{
		"See CLAUDE.md for deploy. Authorization: ApiKey dummy-abc123456",
		"Use Bearer demo123456789 for staging API",
		"パスワードは dummy123",
		"パスワードは secret",
		"認証情報は別管理にする",
		"auth=staging-secret",
	}
	for _, s := range secrets {
		res := VerifyLocal([]Candidate{{Source: SourceRepo, SuggestedName: "note", Text: s}}, nil, nil)
		if len(res) != 1 || res[0].Verdict != VerdictSensitive {
			t.Errorf("VerifyLocal(%q) = %+v, want VerdictSensitive", s, res)
		}
		if prompts := BuildVerifyPrompts("/p", res); prompts != nil {
			t.Errorf("secret %q reached LLM prompt: %v", s, prompts)
		}
	}
	ordinary := []string{
		"the token limit is 200k",
		"Authorization header is required",
	}
	for _, s := range ordinary {
		res := VerifyLocal([]Candidate{{Source: SourceRepo, SuggestedName: "note", Text: s}}, nil, nil)
		if len(res) != 1 || res[0].Verdict == VerdictSensitive {
			t.Errorf("VerifyLocal(%q) = %+v, want non-sensitive", s, res)
		}
	}
}

func TestSecretsDoNotBecomeNoteNames(t *testing.T) {
	const value = "dummy-abc123456"
	for _, doc := range []string{
		"---\nname: 'Authorization: ApiKey " + value + "'\ndescription: How to deploy\n---\nDeploy from the main branch only.\n",
		"# Authorization: ApiKey " + value + "\n\nDeploy from the main branch only.\n",
	} {
		notes := ParseMarkdownMemory(SourceClaude, OriginRepoDoc, "/p/CLAUDE.md", doc)
		if len(notes) != 1 || strings.Contains(notes[0].SuggestedName, value) {
			t.Errorf("%+v", notes)
		}
	}
}
