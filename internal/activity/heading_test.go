package activity

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHeadingKeepsOperationsWithoutArguments(t *testing.T) {
	for command, want := range map[string]string{
		"git diff -- dir/pretty.go":                                          "git diff pretty.go",
		"git diff -- app/.env":                                               "git diff",
		"git show -- private/secret.yaml":                                    "git show",
		"git commit -m credentials.go":                                       "git commit",
		"/bin/zsh -lc 'cd internal/engine; cat -n build.go; cat -n exec.go'": "cat build.go",
		"sh -c \"rtk go test ./... -run Sensitive\"":                         "go test",
		"env FOO=private echo mysecret":                                      "",
		"git status --short":                                                 "git status", "git -C /private log": "git", "make coverage-unit": "make coverage-unit",
		"gh pr view 123 --json body": "gh pr", "cargo test foo": "cargo test", "pnpm run auth": "pnpm run",
		"rg -n 'query' lib/foo.go": "rg", "sed -n '80,120p' ./dir/some.go | cat": "sed some.go",
		"nl -ba Makefile": "nl Makefile", "cat .env": "cat", "cat /tmp/secret.yml": "cat", "cat /private/a b.go": "cat b.go",
		"ls -a": "ls", "bash ./private.sh": "bash", "cd ~/src": "cd", "zsh -c 'cd . && rtk go vet ./...'": "go vet",
		"custom-command raw": "", "\t | cat data": "", "cat github_pat_XX.go": "cat", "rm -rf /private": "rm",
	} {
		if got := commandHeading(command); got != want {
			t.Errorf("%q -> %q, want %q", command, got, want)
		}
	}
	for _, tc := range []struct {
		kind        Kind
		name, input string
		want        Heading
	}{
		{Command, "PowerShell", "git log -1", Heading{"PowerShell", "git log"}},
		{Command, "Bash", "custom-command raw", Heading{Tool: "Bash"}},
		{Command, "PowerShell", "custom-command raw", Heading{Tool: "PowerShell"}},
		{Command, "unknown", "custom-command raw", Heading{}},
		{Read, "Read", "/tmp/not saved.go", Heading{}},
		{Read, "Read", "/tmp/.hidden.go", Heading{}},
		{Read, "Read", "README.md", Heading{"", "README.md"}},
		{Edit, "Write", "internal/app.go, README.md", Heading{"Write", "app.go"}},
		{Edit, "Edit", "/private/.env", Heading{}},
		{Search, "WebSearch", "sensitive", Heading{Tool: "WebSearch"}},
		{Search, "WebFetch", "https://domain", Heading{Tool: "WebFetch"}},
		{Search, "grep", "secret query", Heading{Tool: "Grep"}},
		{MCP, "mcp__hive__memory_read", "auth", Heading{Tool: "mcp__hive__memory_read"}},
		{MCP, "mcp__custom__fetch", "auth", Heading{Tool: "fetch"}},
		{MCP, "mcp__custom__my_secret_key", "auth", Heading{}},
		{Other, "custom", "", Heading{}},
	} {
		if got := historyHeading(tc.kind, tc.name, tc.input); got != tc.want {
			t.Errorf("%+v -> %+v", tc, got)
		}
	}
}

func TestJournalHeadingsAreBoundedAndSeparateFromLiveDetails(t *testing.T) {
	// Exhausting MaxTraffic (output budget) must not truncate live Command inputs.
	var event Event
	tr := Trace{Observe: func(e Event) { event = e }, Details: true, used: MaxTraffic}
	tr.StartNamed("wire-1", Command, "Bash", "go test ./... --token cmd-arg")
	if event.Input != "go test ./... --token cmd-arg" || event.Subject != "" || event.Truncated {
		t.Fatal(event)
	}
	tr.EndNamed("wire-1", Command, "Bash", Completed, new(0), "pwd", "output-secret")
	tr.EndNamed("wire-2", MCP, "mcp__hive__report_quota", Completed, nil, "mcp-secret", "output-secret")
	tr.StartNamed("wire-3", Search, "WebSearch", "search-secret")
	tr.End("wire-3", Search, Completed, nil, "", "output-secret")
	log := tr.Close()
	data, _ := json.Marshal(log)
	// Scripts keeps the command verbatim, while wire IDs, tool output, MCP
	// arguments and search queries must still never enter the journal.
	if log.Scripts[1] != "go test ./... --token cmd-arg" || log.Headings[1] != (Heading{Tool: "Bash", Subject: "go test"}) || log.Headings[2].Tool != "mcp__hive__report_quota" {
		t.Fatal(string(data))
	}
	for _, secret := range []string{"wire-1", "wire-2", "wire-3", "output-secret", "mcp-secret", "search-secret"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("unexpected secret %q in %s", secret, string(data))
		}
	}
	clone := log.Clone()
	delete(clone.Headings, 1)
	delete(clone.Scripts, 1)
	if log.Headings[1].Subject != "go test" || log.Scripts[1] != "go test ./... --token cmd-arg" {
		t.Fatal(log)
	}
	var saved Log
	if json.Unmarshal(data, &saved) != nil || saved.Headings[1].Subject != "go test" || saved.Scripts[1] != "go test ./... --token cmd-arg" {
		t.Fatal(saved)
	}
	summary, _ := json.Marshal(saved.Summary())
	if strings.Contains(string(summary), "go test") || strings.Contains(string(summary), "report_quota") || strings.Contains(string(summary), "cmd-arg") {
		t.Fatal(string(summary))
	}

	// When the script budget is spent, live Command events fall back to Subject.
	spent := Trace{Observe: func(e Event) { event = e }, Details: true, scriptsFull: true}
	spent.StartNamed("wire-4", Command, "Bash", "go test ./... --token cmd-arg")
	if event.Input != "" || event.Subject != "go test" || !event.Truncated {
		t.Fatal(event)
	}
	if got := spent.Close(); !got.Clipped || len(got.Scripts) != 0 || got.Headings[1] != (Heading{Tool: "Bash", Subject: "go test"}) {
		t.Fatal(got)
	}
}
