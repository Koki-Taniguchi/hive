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
	var event Event
	tr := Trace{Observe: func(e Event) { event = e }, Details: true, used: MaxTraffic}
	tr.StartNamed("private-1", Command, "Bash", "go test ./... --token private")
	if event.Input != "" || event.Subject != "go test" || !event.Truncated {
		t.Fatal(event)
	}
	tr.EndNamed("private-1", Command, "Bash", Completed, new(0), "pwd", "private")
	tr.EndNamed("private-2", MCP, "mcp__hive__report_quota", Completed, nil, "private", "private")
	tr.StartNamed("private-3", Search, "WebSearch", "private search")
	tr.End("private-3", Search, Completed, nil, "", "private")
	log := tr.Close()
	data, _ := json.Marshal(log)
	if strings.Contains(string(data), "private") || !strings.Contains(string(data), "go test") || log.Headings[2].Tool != "mcp__hive__report_quota" {
		t.Fatal(string(data))
	}
	clone := log.Clone()
	delete(clone.Headings, 1)
	if log.Headings[1].Subject != "go test" {
		t.Fatal(log)
	}
	var saved Log
	if json.Unmarshal(data, &saved) != nil || saved.Headings[1].Subject != "go test" {
		t.Fatal(saved)
	}
	summary, _ := json.Marshal(saved.Summary())
	if strings.Contains(string(summary), "go test") || strings.Contains(string(summary), "report_quota") {
		t.Fatal(string(summary))
	}
}
