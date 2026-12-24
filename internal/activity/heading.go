package activity

import (
	"path"
	"slices"
	"strings"
)

// Headings are always short, derived labels and never raw input. In Log,
// verbatim storage is restricted to Command Scripts and Thoughts; tool output,
// search queries, MCP arguments and child prompts are never stored.
type Heading struct {
	Tool    string `json:"tool,omitempty"`
	Subject string `json:"subject,omitempty"`
}

func historyHeading(kind Kind, name, input string) Heading {
	var h Heading
	switch kind {
	case Command:
		h.Subject = commandHeading(input)
		switch strings.ToLower(name) {
		case "bash":
			h.Tool = "Bash"
		case "powershell":
			h.Tool = "PowerShell"
		}
	case Read, Edit:
		first, _, _ := strings.Cut(input, ", ")
		h.Subject = sourceFile(first)
		switch name {
		case "Write", "MultiEdit", "NotebookEdit", "ImageView", "LS":
			h.Tool = name
		}
	case Search:
		switch strings.ToLower(name) {
		case "websearch":
			h.Tool = "WebSearch"
		case "webfetch":
			h.Tool = "WebFetch"
		case "grep", "glob", "find":
			h.Tool = strings.ToUpper(name[:1]) + strings.ToLower(name[1:])
		}
	case MCP, Delegate, Other:
		h.Tool = actionName(name)
	}
	// A string slice into a large command must not pin the whole buffer.
	h.Tool = strings.Clone(h.Tool)
	h.Subject = strings.Clone(h.Subject)
	return h
}

// Only known operation names can be persisted. Custom server names can
// contain account identifiers, and other tool names are untrusted.
func actionName(name string) string {
	op := name
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		_, op, _ = strings.Cut(rest, "__")
	}
	switch op {
	case "thread_list", "thread_read", "memory_read", "memory_search", "memory_write",
		"service_tools", "service_call", "delegate_task", "spawn_agent", "wait_agents", "report_quota", "update_steps",
		"pr_read", "pr_create", "pr_update", "pr_comment", "pr_merge",
		"exec_command", "write_stdin", "apply_patch", "update_plan", "read_file", "list_files",
		"search_files", "list_directory", "fetch", "search", "Agent", "Task",
		"Script", "ImageGeneration", "Sleep", "ContextCompaction":
		if strings.HasPrefix(name, "mcp__hive__") {
			return name
		}
		return op
	}
	return ""
}

// ServiceTool reports whether a hive tool stands for a tool of a connected
// service. The input of its live events is a label such as "Drive: search".
func ServiceTool(name string) bool {
	return name == "mcp__hive__service_tools" || name == "mcp__hive__service_call"
}

func sourceFile(raw string) string {
	file := path.Base(strings.TrimSpace(raw))
	if len(file) < 3 || len(file) > 64 || file[0] == '.' || file[0] == '-' {
		return ""
	}
	switch strings.ToLower(path.Ext(file)) {
	case ".go", ".mod", ".rs", ".js", ".jsx", ".ts", ".tsx", ".css", ".html", ".py", ".rb", ".java", ".kt", ".md", ".sh", ".c", ".h", ".cpp", ".swift", ".sql", ".toml", ".yaml", ".yml":
	default:
		switch file {
		case "Makefile", "Dockerfile", "Justfile":
			return file
		}
		return ""
	}
	for _, r := range file {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return ""
		}
	}
	lower := strings.ToLower(file)
	for _, word := range []string{"secret", "credential", "password", "token", "private", "api_key", "apikey", "id_rsa", "sk-", "ghp_", "github_pat_", "xox", "akia"} {
		if strings.Contains(lower, word) {
			return ""
		}
	}
	return file
}

// Only recognize the executable, fixed subcommands and a source file for
// file readers. Do not expand quotes, substitutions or environment values.
func commandHeading(raw string) string {
	line := strings.TrimSpace(raw[:min(len(raw), MaxDetail)])
	for range 3 {
		word, args, _ := strings.Cut(line, " ")
		switch path.Base(word) {
		case "bash", "sh", "zsh", "fish":
			flag, body, _ := strings.Cut(strings.TrimSpace(args), " ")
			if flag != "-c" && flag != "-lc" {
				return path.Base(word)
			}
			line = strings.Trim(strings.TrimSpace(body), "'\"")
		case "rtk":
			line = strings.TrimSpace(args)
		case "cd":
			i := strings.IndexAny(args, ";&\n")
			if i < 0 {
				return "cd"
			}
			line = strings.TrimLeft(args[i:], ";& \t\r\n")
		default:
			return operation(line)
		}
	}
	return operation(line)
}

func operation(line string) string {
	if i := strings.IndexAny(line, ";&|\n\r<>"); i >= 0 {
		line = line[:i]
	}
	words := strings.Fields(line)
	if len(words) == 0 {
		return ""
	}
	name := path.Base(words[0])
	var sub string
	switch name {
	case "go":
		sub = "test build vet fmt fix list run generate mod env tool version install work"
	case "git":
		sub = "status log show diff add restore checkout switch branch worktree commit push pull fetch clone grep rev-parse ls-files tag"
	case "make":
		sub = "test build vet coverage-unit pbt integration race lint check fmt clean"
	case "gh":
		sub = "pr repo run release workflow issue"
	case "cargo":
		sub = "test build run check fmt clippy"
	case "npm", "pnpm", "yarn", "bun":
		sub = "test run build install lint dev"
	case "cat", "head", "tail", "sed", "nl", "wc", "stat":
		if len(words) > 1 {
			if file := sourceFile(words[len(words)-1]); file != "" {
				return name + " " + file
			}
		}
	case "rg", "grep", "find", "ls", "pwd", "diff", "awk", "sort", "cut", "test", "gofmt", "python", "python3", "node", "pytest", "docker", "curl", "mkdir", "cp", "mv", "rm", "touch", "du", "ps", "which", "date", "echo", "printf", "apply_patch":
	default:
		return ""
	}
	if len(words) > 1 && slices.Contains(strings.Fields(sub), words[1]) {
		title := name + " " + words[1]
		if name == "git" && len(words) >= 4 && words[len(words)-2] == "--" {
			switch words[1] {
			case "diff", "show", "add", "status", "restore", "log", "ls-files":
				if file := sourceFile(words[len(words)-1]); file != "" {
					return title + " " + file
				}
			}
		}
		return title
	}
	return name
}
