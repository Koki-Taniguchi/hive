package terminal

import (
	"path"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

type commandDoc struct {
	name   string
	desc   string
	submit bool // immediately execute on Enter without needing arguments
}

var popupCommands = []commandDoc{
	{"/model", "Select CLI and model", true},
	{"/effort", "Set reasoning effort (low/medium/high/xhigh/max)", true},
	{"/orch", "Toggle role-based auto routing & delegation", true},
	{"/team", "View or edit specialist role roster", true},
	{"/resume", "Resume a saved conversation", true},
	{"/status", "Show active run, workspace, and quota", true},
	{"/usage", "Show token usage and rate limits", true},
	{"/diff", "Show workspace diff", true},
	{"/mention", "Attach file or line range to next prompt", false},
	{"/permissions", "View or change permission mode", true},
	{"/auto", "Enable auto-review permission mode", true},
	{"/dangerous", "Toggle DANGEROUS mode (skip all prompts)", true},
	{"/plan", "Switch to plan mode / request a plan", false},
	{"/memory", "View or edit project memory notes", true},
	{"/global-memory", "View or edit global memory notes", true},
	{"/draft", "Stash or restore draft prompts & attachments", true},
	{"/compact", "Compact prior conversation turns", true},
	{"/clear", "Clear screen and start a fresh session", true},
	{"/new", "Start a new conversation", true},
	{"/worktree", "Start in a dedicated git worktree", false},
	{"/scratch", "Start in a temporary scratch workspace", true},
	{"/fork", "Fork from current conversation", false},
	{"/rewind", "Rewind thread to a specific run ID", false},
	{"/history", "Show full thread history", true},
	{"/context", "Show active conversation context", true},
	{"/threads", "List threads", true},
	{"/search", "Search threads and messages", false},
	{"/git", "Show git status", true},
	{"/pr", "Watch, link, or manage pull requests", true},
	{"/schedule", "Manage scheduled tasks (cron/interval/once)", true},
	{"/webhook", "Manage HMAC-verified webhooks", true},
	{"/queue", "View or edit pending turn queue", true},
	{"/steer", "Send steering guidance to active turn", false},
	{"/busy", "Set behavior for input while busy", false},
	{"/bg", "Send prompt in background", false},
	{"/follow", "Follow an active turn live", true},
	{"/stop", "Stop the active turn", true},
	{"/rename", "Rename current thread", false},
	{"/retitle", "Regenerate thread title from first prompt", true},
	{"/pin", "Pin thread to top of list", true},
	{"/unpin", "Unpin thread", true},
	{"/settle", "Mark thread as settled", true},
	{"/snooze", "Snooze thread until duration or reset", false},
	{"/archive", "Archive thread", true},
	{"/restore", "Restore thread to active list", true},
	{"/undo-state", "Undo last state change within 5s", true},
	{"/help", "Show command help", true},
	{"/exit", "Quit hive", true},
}

type mentionDoc struct {
	name string
	desc string
}

var popupDelegates = []mentionDoc{
	{"@codex", "Delegate to Codex"},
	{"@claude", "Delegate to Claude Code"},
	{"@agy", "Delegate to Antigravity"},
	{"@pi", "Delegate to Pi"},
	{"@opus", "Delegate to Claude Opus"},
	{"@sonnet", "Delegate to Claude Sonnet"},
	{"@haiku", "Delegate to Claude Haiku"},
}

func (c Client) popup(d dialogue, prefix string, cachedFiles func(dir string) []string) lineinput.Popup {
	if prefix == "" || strings.Contains(prefix, "\n") {
		return lineinput.Popup{}
	}
	// 1. Slash command popup when typing "/..." at start of input.
	if strings.HasPrefix(prefix, "/") && !strings.ContainsAny(prefix, " \t") {
		q := strings.ToLower(prefix)
		var items []lineinput.PopupItem
		for _, cmd := range popupCommands {
			if cmd.name == "/plan" && !c.supportsPlan(d.provider) {
				continue
			}
			if strings.HasPrefix(cmd.name, q) {
				ins := cmd.name
				if !cmd.submit {
					ins += " "
				}
				items = append(items, lineinput.PopupItem{
					Label:       cmd.name,
					Description: cmd.desc,
					Insert:      ins,
					Submit:      cmd.submit,
				})
			}
		}
		if len(items) == 0 {
			for _, cmd := range popupCommands {
				if cmd.name == "/plan" && !c.supportsPlan(d.provider) {
					continue
				}
				if strings.Contains(cmd.name, q[1:]) {
					ins := cmd.name
					if !cmd.submit {
						ins += " "
					}
					items = append(items, lineinput.PopupItem{
						Label:       cmd.name,
						Description: cmd.desc,
						Insert:      ins,
						Submit:      cmd.submit,
					})
				}
			}
		}
		if len(items) == 1 && items[0].Label == q {
			return lineinput.Popup{}
		}
		return lineinput.Popup{Title: "Commands", Start: 0, Items: items}
	}

	// 2. /mention file fuzzy search popup.
	if rest, ok := strings.CutPrefix(prefix, "/mention "); ok && !strings.HasPrefix(strings.TrimLeft(rest, " \t"), "--") {
		trimmed := strings.TrimLeft(rest, " \t")
		if !strings.ContainsAny(trimmed, " \t#") {
			files := cachedFiles(d.dir)
			matched := filterWorkspaceFiles(files, trimmed, 16)
			start := len([]rune(prefix)) - len([]rune(trimmed))
			items := make([]lineinput.PopupItem, len(matched))
			for i, p := range matched {
				items[i] = lineinput.PopupItem{
					Label:       p,
					Description: path.Dir(p),
					Insert:      p,
					Submit:      true,
				}
			}
			return lineinput.Popup{Title: "Attach file (/mention)", Start: start, Items: items}
		}
	}

	// 3. @ delegation / workspace file mention popup at current word.
	runes := []rune(prefix)
	wordStart := len(runes)
	for wordStart > 0 && !unicode.IsSpace(runes[wordStart-1]) {
		wordStart--
	}
	word := string(runes[wordStart:])
	if query, ok := strings.CutPrefix(word, "@"); ok {
		q := strings.ToLower(query)
		var items []lineinput.PopupItem
		for _, del := range popupDelegates {
			if q == "" || strings.Contains(strings.ToLower(del.name), q) {
				items = append(items, lineinput.PopupItem{
					Label:       del.name,
					Description: del.desc,
					Insert:      del.name + " ",
				})
			}
		}
		if files := cachedFiles(d.dir); len(files) > 0 {
			for _, p := range filterWorkspaceFiles(files, query, 12) {
				items = append(items, lineinput.PopupItem{
					Label:       "@" + p,
					Description: "file",
					Insert:      p + " ",
				})
			}
		}
		return lineinput.Popup{Title: "@ Agents / Files", Start: wordStart, Items: items}
	}
	return lineinput.Popup{}
}

func filterWorkspaceFiles(paths []string, query string, limit int) []string {
	tokens := strings.Fields(strings.ToLower(query))
	var exact, rest []string
	for _, p := range paths {
		lower := strings.ToLower(p)
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(lower, tok) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		base := strings.ToLower(path.Base(p))
		if len(tokens) > 0 && strings.HasPrefix(base, tokens[0]) {
			exact = append(exact, p)
		} else {
			rest = append(rest, p)
		}
	}
	out := append(exact, rest...)
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}
