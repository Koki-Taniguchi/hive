package guardian

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

type actionKind int

const (
	otherAction actionKind = iota
	toolAction             // a tool of an MCP server
	commandAction
	editAction
	readAction
)

// operation is what an approval request would do. The checks judge its text.
// The content of an edit is left out, since it may name anything.
type operation struct {
	kind    actionKind
	name    string // of the tool, in lower case
	text    string // in lower case
	command string
	dir     string   // where the command starts, if the request says so
	paths   []string // that an edit writes
	removes bool     // whether an edit deletes a file
	unclear bool     // whether the command hides what it runs
}

// changedFile matches the header of each file in the preview of a Codex patch.
var changedFile = regexp.MustCompile(`(?m)^(add|update|delete) "((?:[^"\\]|\\.)*)"(?: → "((?:[^"\\]|\\.)*)")?$`)

// parseOperation reads the action and details that the providers send, such as
// "claude Bash" with its JSON input. Unknown forms stay otherAction.
func parseOperation(action, details string) operation {
	if strings.HasPrefix(action, "delegate_task ") {
		// The request of a child follows the description of the child.
		if _, own, ok := strings.Cut(action, "] / "); ok {
			action = own
		}
	}
	name := action
	client, rest, _ := strings.Cut(action, " ")
	service := client == "hive" // a connected service, whose name is not ours
	if !service && (slices.Contains([]string{"claude", "codex", "agy"}, client) || strings.HasPrefix(rest, "mcp__")) {
		name = rest
	}
	op := operation{name: strings.ToLower(name), text: strings.ToLower(strings.TrimSpace(action + " " + details))}
	if service || strings.HasPrefix(name, "mcp__") {
		op.kind = toolAction
		return op
	}

	switch action {
	case "codex command": // the directory, then the command
		dir, command, _ := strings.Cut(details, "\n")
		op.dir = dir
		return op.runs(command)
	case "codex file change": // only for files inside the workspace
		var paths []string
		for _, file := range changedFile.FindAllStringSubmatch(details, -1) {
			op.removes = op.removes || file[1] == "delete"
			paths = append(paths, file[2])
			if file[3] != "" {
				paths = append(paths, file[3])
			}
		}
		return op.edits(paths...)
	}

	var input map[string]json.RawMessage
	if json.Unmarshal([]byte(details), &input) != nil {
		// Without JSON, the action itself is a tool with a path, or a command.
		tool, target, _ := strings.Cut(name, " ")
		switch {
		case isEditTool(strings.ToLower(tool)):
			return op.edits(strings.TrimSpace(target + " " + details))
		case target == "" && isReadTool(op.name):
			op.kind = readAction
			return op
		}
		return op.runs(strings.TrimSpace(name + " " + details))
	}
	field := func(keys ...string) (value string) {
		for _, key := range keys {
			if json.Unmarshal(input[key], &value) == nil && value != "" {
				return value
			}
		}
		return ""
	}
	// Any other tool may call something else a command.
	switch {
	case name == "Bash" || name == "Monitor":
		return op.runs(field("command"))
	case client == "agy" && field("CommandLine") != "":
		op.dir = field("Cwd")
		return op.runs(field("CommandLine"))
	case client == "agy" && field("TargetFile") != "":
		return op.edits(field("TargetFile"))
	case isEditTool(op.name):
		return op.edits(field("file_path", "notebook_path"))
	case isReadTool(op.name):
		op.kind = readAction
	}
	return op
}

func isEditTool(name string) bool {
	return slices.Contains([]string{"edit", "write", "multiedit", "notebookedit", "edit_file", "write_file"}, name)
}

func isReadTool(name string) bool {
	return slices.Contains([]string{"read", "glob", "grep", "ls"}, name)
}

// commitMessage matches a literal message, which may mention any command. A
// message with a substitution stays, because the shell runs it.
var commitMessage = regexp.MustCompile("(?s)( -[a-z]*m|--message)[ =]?(?:'[^']*'|\"[^\"`$\\\\]*\"|\"\\$\\(cat <<'EOF'\n.*?\nEOF\n\\s*\\)\")")

func (op operation) runs(command string) operation {
	op.kind, op.command = commandAction, command
	if strings.Contains(command, "git commit") {
		command = commitMessage.ReplaceAllString(command, "$1 message")
	}
	plain, ok := plainWords(command)
	op.text, op.unclear = strings.ToLower(command+plain), !ok
	return op
}

// plainWords repeats each command as the shell sees it, so that the checks also
// find "git 'push'" and "git -C dir push".
func plainWords(line string) (string, bool) {
	parts, ok := shellParts(quietRedirect.ReplaceAllString(line, "$1"))
	if !ok {
		return "", false
	}
	var b strings.Builder
	for _, args := range parts {
		if i := slices.IndexFunc(args, func(arg string) bool { return path.Base(arg) == "git" }); i >= 0 {
			args = slices.Concat(args[:i], []string{"git"}, args[i+1+gitOptions(args[i+1:]):])
		}
		b.WriteString("\n " + strings.Join(args, " ") + " ")
		if script, ok := shellScript(args); ok {
			inner, ok := plainWords(script)
			if !ok {
				return "", false
			}
			b.WriteString(inner)
		}
	}
	return b.String(), true
}

// gitOptions counts the words before the name of the Git command.
func gitOptions(args []string) (n int) {
	for n < len(args) && strings.HasPrefix(args[n], "-") {
		if slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env"}, args[n]) {
			n++
		}
		n++
	}
	return min(n, len(args))
}

// shellScript returns the line that a shell is told to run.
func shellScript(args []string) (string, bool) {
	if len(args) != 3 || args[1] != "-c" && args[1] != "-lc" {
		return "", false
	}
	return args[2], slices.Contains([]string{"bash", "sh", "zsh", "/bin/bash", "/bin/sh", "/bin/zsh"}, args[0])
}

func (op operation) edits(paths ...string) operation {
	op.kind, op.paths = editAction, paths
	op.text = strings.ToLower(strings.Join(paths, "\n"))
	return op
}

func (op operation) pushes() bool {
	return op.kind == commandAction && isPushAction(op.text) || op.kind == toolAction && strings.Contains(op.name, "push")
}

func (op operation) deletes() bool {
	return op.removes || op.kind == commandAction && isDeleteAction(op.text) ||
		op.kind == toolAction && (strings.Contains(op.name, "delete") || strings.Contains(op.name, "remove"))
}

func (op operation) usesNetwork() bool {
	return op.kind == commandAction && isNetworkAction(op.text) || op.name == "webfetch" || op.name == "websearch"
}

func (op operation) onlyReads(at place) bool {
	return op.kind == readAction || op.kind == commandAction && everyPart(op.command, at.from(op.dir), readsFiles)
}

func (op operation) buildsOrEdits(at place) bool {
	if op.kind == commandAction {
		return everyPart(op.command, at.from(op.dir), buildsLocally)
	}
	return op.kind == editAction && len(op.paths) > 0 && !slices.ContainsFunc(op.paths, func(p string) bool { return !at.contains(p) })
}

// place knows the workspace, and the directory in which a command runs.
type place struct {
	root, dir string
	resolve   func(string) (string, bool) // follows symlinks, unless it is nil
}

// from moves on to another directory. Once outside the workspace, the place
// stays unknown, since a "cd" back may fail.
func (at place) from(dir string) place {
	switch {
	case at.dir == "" || dir == "":
	case !at.contains(dir):
		at.dir = ""
	case path.IsAbs(dir):
		at.dir = dir
	default:
		at.dir = path.Join(at.dir, dir)
	}
	return at
}

// contains reports whether a path is below the workspace, apart from the
// settings of Git and the agents, which can run commands.
func (at place) contains(p string) bool {
	if p == "" || p[0] == '~' || !path.IsAbs(at.root) || slices.Contains(strings.Split(p, "/"), "..") {
		return false
	}
	if !path.IsAbs(p) {
		if at.dir == "" {
			return false
		}
		p = path.Join(at.dir, p)
	}
	root := at.root
	if at.resolve != nil {
		var ok, known bool
		p, ok = at.resolve(p)
		root, known = at.resolve(root)
		if !ok || !known {
			return false
		}
	}
	rest, ok := strings.CutPrefix(path.Clean(p)+"/", strings.TrimSuffix(path.Clean(root), "/")+"/")
	return ok && !slices.ContainsFunc(strings.Split(rest, "/"), func(part string) bool {
		return slices.Contains([]string{".git", ".claude", ".codex", ".gemini", ".agents", ".pi", ".mcp.json"}, strings.ToLower(part))
	})
}

// quietRedirect matches redirections that write no file.
var quietRedirect = regexp.MustCompile(`(?:\d?>&\d|&?\d?>>? ?/dev/null)([\s;|&]|$)`)

// variable matches what the shell replaces within double quotes. In single
// quotes it stays, which is not worth telling apart.
var variable = regexp.MustCompile(`\$[\w@*#?!$-]`)

// everyPart reports whether each command of a shell line passes the check, and
// at least one does more than print or change the directory.
func everyPart(line string, at place, check func(args []string, at place) bool) bool {
	parts, ok := shellParts(quietRedirect.ReplaceAllString(line, "$1"))
	if !ok {
		return false
	}
	useful := false
	for _, args := range parts {
		switch args[0] {
		case "cd":
			if len(args) != 2 || strings.HasPrefix(args[1], "-") || variable.MatchString(args[1]) {
				at.dir = "" // home, or the previous directory
			} else {
				at = at.from(args[1])
			}
			continue
		case "echo", "true", "wc":
			continue
		case "bash", "sh", "zsh", "/bin/bash", "/bin/sh", "/bin/zsh":
			if script, ok := shellScript(args); !ok || !everyPart(script, at, check) {
				return false
			}
		default:
			if !check(args, at) {
				return false
			}
		}
		useful = true
	}
	return useful
}

// shellParts splits a line into commands and words. It refuses whatever could
// run or write something unseen, such as substitutions, redirections, comments
// and variables outside quotes.
func shellParts(line string) (parts [][]string, ok bool) {
	var args []string
	var word strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			args = append(args, word.String())
			word.Reset()
			inWord = false
		}
	}
	endPart := func() {
		endWord()
		if len(args) > 0 {
			parts = append(parts, args)
			args = nil
		}
	}
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case ' ', '\t':
			endWord()
		case ';', '|', '&', '\n':
			endPart()
		case '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			word.WriteString(line[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case '"':
			inWord = true
			for i++; ; i++ {
				if i >= len(line) || line[i] == '`' || line[i] == '$' && i+1 < len(line) && strings.IndexByte("({[", line[i+1]) >= 0 {
					return nil, false
				}
				if line[i] == '"' {
					break
				}
				if line[i] == '\\' && i+1 < len(line) && strings.IndexByte("$`\"\\", line[i+1]) >= 0 {
					i++
				}
				word.WriteByte(line[i])
			}
		case '\\', '`', '$', '<', '>', '(', ')', '{', '}', '\r':
			return nil, false
		default:
			if c == '#' && !inWord {
				return nil, false
			}
			word.WriteByte(c)
			inWord = true
		}
	}
	endPart()
	return parts, true
}

// testFlags are harmless flags of the tools that run tests. Others may name a
// program to run, or a file to write or to load.
var testFlags = strings.Fields("run count v race short timeout tags cover covermode coverpkg p parallel failfast shuffle json " +
	"bench benchmem benchtime skip vet list cpu n x a trimpath q vv k tb lf s package workspace release lib nocapture all")

// inWorkspace reports whether a tool works only with the code of the workspace,
// which the agent may change and run anyway.
func inWorkspace(args []string, at place) bool {
	return at.dir != "" && !slices.ContainsFunc(args, func(arg string) bool {
		if name, ok := strings.CutPrefix(arg, "-"); ok {
			name, _, _ = strings.Cut(strings.TrimPrefix(name, "-"), "=")
			return name != "" && !slices.Contains(testFlags, name)
		}
		file, _, _ := strings.Cut(arg, "::") // pytest names a test after it
		return arg != "" && (path.IsAbs(arg) || variable.MatchString(arg) || !at.contains(arg) || !at.contains(file))
	})
}

// onlyFlags reports whether every flag is one of these letters.
func onlyFlags(args []string, letters string) bool {
	return !slices.ContainsFunc(args, func(arg string) bool {
		return strings.HasPrefix(arg, "-") && strings.Trim(strings.TrimLeft(arg, "-"), letters) != ""
	})
}

// readsFiles reports whether a command only reads files or runs tests.
func readsFiles(args []string, at place) bool {
	has := func(prefixes ...string) bool {
		return slices.ContainsFunc(args[1:], func(arg string) bool {
			return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(arg, p) })
		})
	}
	sub := ""
	if len(args) > 1 {
		sub = args[1]
	}
	unsure := slices.ContainsFunc(args, variable.MatchString) // can be a flag
	switch args[0] {
	case "ls", "pwd", "cat", "head", "tail", "stat", "grep":
		return true
	case "find":
		return !unsure && !has("-exec", "-ok", "-delete", "-fprint", "-fls")
	case "git":
		switch sub {
		case "status", "diff", "log", "show":
			return !unsure && !has("--ou") // --output and its abbreviations
		case "branch":
			// A name without --list creates a branch.
			return !unsure && !slices.ContainsFunc(args[2:], func(arg string) bool {
				return !slices.Contains([]string{"--all", "--remotes", "--list", "--show-current"}, arg) &&
					(strings.HasPrefix(arg, "--") || !onlyFlags([]string{arg}, "arv") || !strings.HasPrefix(arg, "-") && !has("--list"))
			})
		}
	case "gofmt":
		return !unsure && has("-l", "--l") && onlyFlags(args[1:], "lds")
	case "pytest":
		return inWorkspace(args[1:], at)
	case "go":
		return (sub == "test" || sub == "vet") && inWorkspace(args[2:], at)
	case "make":
		return len(args) == 2 && sub == "test" && inWorkspace(nil, at)
	case "npm", "cargo":
		return sub == "test" && inWorkspace(args[2:], at)
	}
	return false
}

// buildsLocally also accepts commands that build or format the workspace.
func buildsLocally(args []string, at place) bool {
	switch args[0] {
	case "gofmt", "mkdir":
		letters := map[string]string{"gofmt": "ldsw", "mkdir": "pv"}[args[0]]
		return onlyFlags(args[1:], letters) && !slices.ContainsFunc(args[1:], func(arg string) bool {
			return !strings.HasPrefix(arg, "-") && (variable.MatchString(arg) || !at.contains(arg))
		})
	case "go":
		if len(args) > 1 && args[1] == "build" {
			return inWorkspace(args[2:], at)
		}
	case "make":
		if len(args) == 2 && args[1] == "build" {
			return inWorkspace(nil, at)
		}
	}
	return readsFiles(args, at)
}
