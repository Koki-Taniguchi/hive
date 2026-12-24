package terminal

import (
	"slices"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var slashCommands = []string{
	"/archive", "/auto", "/bg", "/btw", "/busy", "/check", "/clear", "/compact", "/context", "/dangerous", "/diff", "/draft", "/effort", "/exit",
	"/follow", "/fork", "/git", "/global-memory", "/goal", "/help", "/history", "/language", "/mcp", "/memory", "/mention",
	"/model", "/new", "/orch", "/permissions", "/persistent", "/pin", "/plan", "/pr", "/queue", "/rename",
	"/restore", "/resume", "/retitle", "/rewind", "/schedule", "/scratch", "/search", "/settle", "/shell",
	"/skill", "/skills", "/snooze", "/status", "/steer", "/steps", "/stop", "/team", "/thinking", "/threads", "/undo-state", "/unpin",
	"/usage", "/webhook", "/worktree",
}

var delegateMentions = []string{
	"@agy", "@claude", "@codex", "@fable", "@haiku", "@opus", "@pi", "@sonnet",
}

var subcommandCandidates = map[string][]string{
	"/auto":          {"off", "on"},
	"/busy":          {"queue", "reject", "steer"},
	"/check":         {"off", "on"},
	"/compact":       {"--boundary", "auto"},
	"/dangerous":     {"off", "on"},
	"/diff":          {"--ignore-space", "--path", "--revision", "--search", "--source"},
	"/draft":         {"drop", "list", "pop", "save"},
	"/global-memory": {"list", "off", "on", "remove", "search", "set", "show", "undo"},
	"/goal":          {"accept", "check", "clear", "reject", "set", "status"},
	"/help":          {"all"},
	"/language":      languageCandidates(),
	"/mcp":           {"add", "disable", "enable", "get", "list", "login", "logout", "remove"},
	"/memory":        {"auto", "import", "list", "off", "on", "remove", "search", "set", "show", "undo"},
	"/mention":       {"--clear", "--remove", "--show"},
	"/orch":          {"mode", "off", "on"},
	"/persistent":    {"off", "on", "rule", "status"},
	"/pr":            {"check", "comment", "create", "link", "list", "merge", "status", "unlink", "unwatch", "watch"},
	"/queue":         {"add", "cancel", "edit", "list", "now", "pause", "resume"},
	"/resume":        {"--all"},
	"/schedule":      {"add", "delete", "edit", "list", "pause", "resume", "run", "show"},
	"/shell":         {"--clear", "--list", "--remove", "--show"},
	"/skills":        {"agents", "check", "disable", "enable", "list", "show"},
	"/snooze":        {"30m", "2h", "forever", "reset"},
	"/team":          {"list", "reset", "set", "use"},
	"/thinking":      {"off", "on"},
	"/threads":       {"active", "all", "archived", "pinned", "running", "settled", "snoozed"},
	"/usage":         {"--all", "--group-by", "--model", "--provider", "--refresh", "--since"},
	"/webhook":       {"add", "delete", "deliveries", "disable", "enable", "list", "show", "test"},
}

func (c Client) complete(d dialogue, prefix string) lineinput.Completion {
	if prefix == "" {
		return lineinput.Completion{}
	}
	// Complete slash command name at start of input.
	if strings.HasPrefix(prefix, "/") && !strings.ContainsAny(prefix, " \t\n") {
		var matches []string
		for _, cmd := range slashCommands {
			if cmd == "/plan" && !c.supportsPlan(d.provider) {
				continue
			}
			if strings.HasPrefix(cmd, prefix) {
				matches = append(matches, cmd)
			}
		}
		if len(matches) == 1 {
			matches[0] += " "
		}
		return lineinput.Completion{Start: 0, Candidates: matches}
	}

	// Complete arguments and options of a slash command (single or multi-arg).
	if cmd, prior, current, start, ok := slashOptionContext(prefix); ok {
		if len(prior) == 0 {
			if matches := matchCandidates(c.argCandidates(d.provider, cmd), current); len(matches) > 0 {
				return lineinput.Completion{Start: start, Candidates: matches}
			}
		}
		if _, opts := c.slashOptionsFor(d, cmd, prior, current, nil); len(opts) > 0 {
			if modelArgument(cmd, prior) {
				opts = filterOptions(opts, current, true)
				current = ""
			}
			pool := make([]string, len(opts))
			for i, o := range opts {
				pool[i] = o.value
			}
			slices.Sort(pool)
			return lineinput.Completion{
				Start:      start,
				Candidates: matchCandidates(pool, current),
			}
		}
	}

	// Complete @provider / @model delegation mentions at the current word.
	runes := []rune(prefix)
	wordStart := len(runes)
	for wordStart > 0 && !unicode.IsSpace(runes[wordStart-1]) {
		wordStart--
	}
	word := string(runes[wordStart:])
	if strings.HasPrefix(word, "@") {
		matches := matchCandidates(delegateMentions, word)
		if len(matches) == 1 {
			matches[0] += " "
		}
		return lineinput.Completion{Start: wordStart, Candidates: matches}
	}
	return lineinput.Completion{}
}

func (c Client) argCandidates(provider, cmd string) []string {
	if cmd == "/permissions" {
		modes := policy.Permissions(provider)
		names := make([]string, 0, len(modes))
		for _, m := range modes {
			names = append(names, m.Name())
		}
		slices.Sort(names)
		return names
	}
	return subcommandCandidates[cmd]
}

func matchCandidates(pool []string, prefix string) []string {
	var out []string
	for _, item := range pool {
		if strings.HasPrefix(item, prefix) {
			out = append(out, item)
		}
	}
	return out
}
