package activity

import (
	"encoding/json"
	"reflect"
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

func TestHistoryHeadingKindsAndActions(t *testing.T) {
	for _, tc := range []struct {
		kind        Kind
		name, input string
		want        Heading
	}{
		{Edit, "MultiEdit", "dir/app.go", Heading{"MultiEdit", "app.go"}},
		{Edit, "NotebookEdit", "dir/app.go", Heading{"NotebookEdit", "app.go"}},
		{Read, "ImageView", "dir/app.go", Heading{"ImageView", "app.go"}},
		{Read, "LS", "dir/app.go", Heading{"LS", "app.go"}},
		{Delegate, "Agent", "prompt", Heading{Tool: "Agent"}},
		{Other, "Sleep", "5s", Heading{Tool: "Sleep"}},
	} {
		if got := historyHeading(tc.kind, tc.name, tc.input); got != tc.want {
			t.Errorf("historyHeading(%v, %q, %q) = %+v, want %+v", tc.kind, tc.name, tc.input, got, tc.want)
		}
	}

	knownActions := []string{
		"thread_list", "thread_read", "memory_read", "memory_search", "memory_write",
		"service_tools", "service_call", "delegate_task", "spawn_agent", "wait_agents", "report_quota", "update_steps",
		"pr_read", "pr_create", "pr_update", "pr_comment", "pr_merge",
		"exec_command", "write_stdin", "apply_patch", "update_plan", "read_file", "list_files",
		"search_files", "list_directory", "fetch", "search", "Agent", "Task",
		"Script", "ImageGeneration", "Sleep", "ContextCompaction",
	}
	for _, op := range knownActions {
		if got := actionName(op); got != op {
			t.Errorf("actionName(%q) = %q, want %q", op, got, op)
		}
		hiveName := "mcp__hive__" + op
		if got := actionName(hiveName); got != hiveName {
			t.Errorf("actionName(%q) = %q, want %q", hiveName, got, hiveName)
		}
		if got := actionName("mcp__ext__" + op); got != op {
			t.Errorf("actionName(%q) = %q, want %q", "mcp__ext__"+op, got, op)
		}
	}
	for _, unknown := range []string{"", "custom", "foo__Agent", "mcp__hive__unknown", "mcp__ext__unknown"} {
		if got := actionName(unknown); got != "" {
			t.Errorf("actionName(%q) = %q, want empty", unknown, got)
		}
	}
}

func TestServiceTool(t *testing.T) {
	for name, want := range map[string]bool{
		"mcp__hive__service_tools": true,
		"mcp__hive__service_call":  true,
		"mcp__hive__memory_read":   false,
		"service_tools":            false,
		"":                         false,
	} {
		if got := ServiceTool(name); got != want {
			t.Errorf("ServiceTool(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSourceFileBoundaries(t *testing.T) {
	maxName := strings.Repeat("a", 61) + ".go"
	tooLong := strings.Repeat("a", 62) + ".go"
	for raw, want := range map[string]string{
		"  dir/app.go  ": "app.go",
		"a.c":            "a.c",
		maxName:          maxName,
		tooLong:          "",
		"-flag.go":       "",
		".hidden.go":     "",
		"Makefile":       "Makefile",
		"Dockerfile":     "Dockerfile",
		"Justfile":       "Justfile",
		"a-z_A-Z_09.go":  "a-z_A-Z_09.go",
		"bad{file.go":    "",
		"bad[file.go":    "",
		"bad:file.go":    "",
		"noext":          "",
	} {
		if got := sourceFile(raw); got != want {
			t.Errorf("sourceFile(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCommandHeadingWrappersAndOperations(t *testing.T) {
	atLimit := "cat " + strings.Repeat(" ", MaxDetail-len("cat ")-len("a.go")) + "a.go"
	overLimit := "cat " + strings.Repeat(" ", MaxDetail+1-len("cat ")-len("a.go")) + "a.go"

	for command, want := range map[string]string{
		"  rtk go test":              "go test",
		atLimit:                      "cat a.go",
		overLimit:                    "cat",
		"rtk rtk rtk go test":        "go test",
		"rtk rtk rtk rtk go test":    "",
		"fish -c 'go test'":          "go test",
		"sh  -c 'go test'":           "go test",
		"sh -c  'go test'":           "go test",
		"rtk  rtk go test":           "go test",
		"cd && go test":              "go test",
		"cat a.go | head | tail":     "cat a.go",
		";/bin/ls":                   "",
		"npm test":                   "npm test",
		"yarn build":                 "yarn build",
		"bun dev":                    "bun dev",
		"cat":                        "cat",
		"head a.go":                  "head a.go",
		"tail a.go":                  "tail a.go",
		"wc a.go":                    "wc a.go",
		"stat a.go":                  "stat a.go",
		"git diff -- dir/app.go":     "git diff app.go",
		"git show -- dir/app.go":     "git show app.go",
		"git add -- dir/app.go":      "git add app.go",
		"git status -- dir/app.go":   "git status app.go",
		"git restore -- dir/app.go":  "git restore app.go",
		"git log -- dir/app.go":      "git log app.go",
		"git ls-files -- dir/app.go": "git ls-files app.go",
		"git diff dir/app.go":        "git diff",
		"git diff HEAD dir/app.go":   "git diff",
		"git checkout -- dir/app.go": "git checkout",
	} {
		if got := commandHeading(command); got != want {
			t.Errorf("commandHeading(%q) = %q, want %q", command, got, want)
		}
	}

	for _, cmd := range []string{
		"rg", "grep", "find", "ls", "pwd", "diff", "awk", "sort", "cut", "test",
		"gofmt", "python", "python3", "node", "pytest", "docker", "curl", "mkdir",
		"cp", "mv", "rm", "touch", "du", "ps", "which", "date", "echo", "printf",
		"apply_patch",
	} {
		if got := commandHeading(cmd + " secret-arg"); got != cmd {
			t.Errorf("commandHeading(%q) = %q, want %q", cmd+" secret-arg", got, cmd)
		}
	}
}

// A label must not keep the text around it in memory.
func TestHistoryHeadingDetachesInputBuffers(t *testing.T) {
	command := strings.Repeat("x", MaxDetail) + "make"
	name := command[MaxDetail:]
	if h := historyHeading(Command, "Bash", name); h.Subject != "make" || reflect.ValueOf(h.Subject).Pointer() == reflect.ValueOf(name).Pointer() {
		t.Fatal(h)
	}
	tool := (command + "Write")[len(command):]
	if h := historyHeading(Edit, tool, ""); h.Tool != "Write" || reflect.ValueOf(h.Tool).Pointer() == reflect.ValueOf(tool).Pointer() {
		t.Fatal(h)
	}
}
