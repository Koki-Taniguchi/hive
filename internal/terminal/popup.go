package terminal

import (
	"path"
	"strings"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type commandDoc struct {
	name   string
	desc   string
	submit bool // immediately execute on Enter without needing arguments
}

type optionDoc struct {
	value  string
	desc   string
	submit bool // true when selecting this option completes the command
}

var popupCommands = []commandDoc{
	{"/model", "Select CLI and model", true},
	{"/effort", "Set reasoning effort (low/medium/high/xhigh/max)", true},
	{"/orch", "Toggle orchestration (on/off/mode supervisor|direct)", true},
	{"/steps", "Show current task step progress checklist", true},
	{"/persistent", "Persistent Guardian shadow reviewer (on/off/status/rule)", true},
	{"/team", "View or edit specialist role roster", true},
	{"/thinking", "Toggle inline agent thinking display (on/off)", true},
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
	{"/skills", "List or check discovered Agent Skills & AGENTS.md", true},
	{"/skill", "Activate an Agent Skill by name", false},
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

var modelOptionDocs = []optionDoc{
	{"codex/gpt-6.3-astra", "Codex Astra 6.3 (orchestrator/review)", false},
	{"agy/gemini-4-neon-high", "Antigravity Neon 4 High (coding)", false},
	{"agy/gemini-4-neon-xhigh", "Antigravity Neon 4 XHigh", false},
	{"agy/gemini-4-hydrogen-medium", "Antigravity Hydrogen 4 Medium (writer)", false},
	{"agy/gemini-4-hydrogen-low", "Antigravity Hydrogen 4 Low (search)", false},
	{"claude/opus", "Claude Opus", false},
	{"claude/sonnet", "Claude Sonnet", false},
	{"claude/haiku", "Claude Haiku (fast)", false},
	{"codex/gpt-6.0-luna", "Codex Luna 6", false},
	{"pi/deepseek/deepseek-chat", "Pi DeepSeek", false},
}

var effortOptionDocs = []optionDoc{
	{"default", "Provider default", true},
	{"low", "Fast, low cost", true},
	{"medium", "Balanced default", true},
	{"high", "Deep reasoning (coding)", true},
	{"xhigh", "Maximum rigor (design & review)", true},
	{"max", "Max effort where supported", true},
}

var diffFlagDocs = []optionDoc{
	{"--source", "Diff source: working | base | commit | turn", false},
	{"--path", "Filter diff to a workspace file", false},
	{"--revision", "Compare against git ref", false},
	{"--search", "Filter diff lines containing text", false},
	{"--ignore-space", "Ignore whitespace changes", true},
}

var commandOptions = map[string][]optionDoc{
	"/auto": {
		{"on", "Enable auto-review permission mode", true},
		{"off", "Disable auto mode", true},
	},
	"/busy": {
		{"reject", "Reject new sends while active", true},
		{"queue", "Queue sends behind active turn", true},
		{"steer", "Steer active turn when supported", true},
	},
	"/compact": {
		{"auto", "Toggle auto-compaction: on|off [50-99]", false},
		{"--boundary", "Compact up to a specific run ID", false},
	},
	"/dangerous": {
		{"on", "Skip all permission prompts", true},
		{"off", "Exit DANGEROUS mode", true},
	},
	"/diff": diffFlagDocs,
	"/draft": {
		{"list", "List saved drafts", true},
		{"save", "Save a draft prompt", false},
		{"pop", "Restore most recent draft", true},
		{"drop", "Delete a draft", false},
	},
	"/effort": effortOptionDocs,
	"/global-memory": {
		{"list", "List global memory notes", true},
		{"on", "Enable global memory injection", true},
		{"off", "Disable global memory injection", true},
		{"show", "Show one note by name", false},
		{"search", "Search global notes", false},
		{"set", "Create or update a note", false},
		{"remove", "Delete a note", false},
		{"undo", "Undo last note edit", true},
	},
	"/help": {
		{"all", "Show full command reference", true},
	},
	"/memory": {
		{"list", "List project memory notes", true},
		{"on", "Enable project memory", true},
		{"off", "Disable project memory", true},
		{"auto", "Toggle auto-memory: on | off", false},
		{"import", "Import & verify memories from 4 CLIs", false},
		{"show", "Show one note by name", false},
		{"search", "Search project notes", false},
		{"set", "Create or update a note", false},
		{"remove", "Delete a note", false},
		{"undo", "Undo last note edit", true},
	},
	"/mention": {
		{"--show", "List attached files", true},
		{"--remove", "Remove an attachment by index", false},
		{"--clear", "Clear all attachments", true},
	},
	"/model": append([]optionDoc{
		{"--refresh", "Refresh provider model catalog", true},
		{"codex", "Switch provider to Codex", true},
		{"claude", "Switch provider to Claude Code", true},
		{"agy", "Switch provider to Antigravity", true},
		{"pi", "Switch provider to Pi", true},
	}, submitOptions(modelOptionDocs)...),
	"/orch": {
		{"on", "Enable orchestration & delegation", true},
		{"off", "Disable orchestration (pin target)", true},
		{"mode", "Set routing mode: supervisor | direct", false},
	},
	"/persistent": {
		{"on", "Enable Persistent Guardian shadow reviewer", true},
		{"off", "Disable Persistent Guardian mode", true},
		{"status", "Show Guardian context, board posts, and verdicts", true},
		{"rule", "Record a persistent policy rule (e.g. no push)", false},
	},
	"/pr": {
		{"list", "List watched PRs", true},
		{"status", "Show PR status", true},
		{"watch", "Watch a PR for CI/review events", false},
		{"unwatch", "Stop watching a PR", false},
		{"link", "Link PR to current thread", false},
		{"unlink", "Unlink PR from current thread", true},
		{"check", "Check watched PRs now", true},
		{"create", "Create a pull request", false},
		{"comment", "Comment on a pull request", false},
		{"merge", "Merge a pull request", false},
	},
	"/queue": {
		{"list", "Show pending turn queue", true},
		{"add", "Add a prompt to the queue", false},
		{"edit", "Edit a queued prompt", false},
		{"cancel", "Cancel a queued prompt", false},
		{"now", "Move queued prompt to front", false},
		{"pause", "Pause queue execution", true},
		{"resume", "Resume queue execution", true},
	},
	"/resume": {
		{"--all", "Show threads across all projects", true},
	},
	"/schedule": {
		{"list", "List scheduled tasks", true},
		{"add", "Create a scheduled task", false},
		{"show", "Inspect one schedule", false},
		{"edit", "Modify a schedule", false},
		{"pause", "Pause a schedule", false},
		{"resume", "Resume a schedule", false},
		{"run", "Trigger a schedule immediately", false},
		{"delete", "Delete a schedule", false},
	},
	"/skills": {
		{"list", "List discovered Agent Skills", true},
		{"show", "Show a skill's SKILL.md body", false},
		{"check", "Validate skill frontmatter", true},
		{"agents", "Show loaded AGENTS.md hierarchy", true},
	},
	"/snooze": {
		{"30m", "Snooze for 30 minutes", true},
		{"2h", "Snooze for 2 hours", true},
		{"forever", "Snooze indefinitely", true},
		{"reset", "Clear snooze", true},
	},
	"/team": {
		{"list", "Show specialist role roster", true},
		{"set", "Set role model: /team set <role> <provider/model> [effort]", false},
		{"use", "Switch target to a role's primary model", false},
		{"reset", "Reset team roster to bundled defaults", true},
	},
	"/thinking": {
		{"on", "Show inline agent thinking blocks", true},
		{"off", "Hide inline thinking blocks (spinner only)", true},
	},
	"/threads": {
		{"active", "Show active threads", true},
		{"all", "Show all threads", true},
		{"running", "Show currently running threads", true},
		{"pinned", "Show pinned threads", true},
		{"settled", "Show settled threads", true},
		{"snoozed", "Show snoozed threads", true},
		{"archived", "Show archived threads", true},
	},
	"/usage": {
		{"--all", "Include all projects", true},
		{"--provider", "Filter by provider", false},
		{"--model", "Filter by model", false},
		{"--since", "Filter by time range (e.g. 24h, 7d)", false},
		{"--refresh", "Refresh provider quota snapshots", true},
	},
	"/webhook": {
		{"list", "List configured webhooks", true},
		{"add", "Register a webhook endpoint", false},
		{"show", "Show webhook details", false},
		{"enable", "Enable a webhook", false},
		{"disable", "Disable a webhook", false},
		{"test", "Send a signed test delivery", false},
		{"deliveries", "List recent deliveries", false},
		{"delete", "Delete a webhook", false},
	},
}

func submitOptions(in []optionDoc) []optionDoc {
	out := make([]optionDoc, len(in))
	for i, o := range in {
		o.submit = true
		out[i] = o
	}
	return out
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

	// 2. /mention file fuzzy search popup (non-flag argument).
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

	// 3. Slash command option / subcommand / multi-argument suggest popup.
	if strings.HasPrefix(prefix, "/") {
		if p := c.slashOptionPopup(d, prefix, cachedFiles); len(p.Items) > 0 {
			return p
		}
	}

	// 4. @ delegation / workspace file mention popup at current word.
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

// slashOptionContext parses a slash command prefix into the command name,
// completed prior arguments, the active word being typed, and its rune offset.
func slashOptionContext(prefix string) (cmd string, prior []string, current string, start int, ok bool) {
	if !strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "\n") {
		return "", nil, "", 0, false
	}
	idx := strings.IndexAny(prefix, " \t")
	if idx < 0 {
		return "", nil, "", 0, false
	}
	cmd = strings.ToLower(prefix[:idx])
	runes := []rune(prefix)
	if unicode.IsSpace(runes[len(runes)-1]) {
		prior = strings.Fields(prefix[idx:])
		return cmd, prior, "", len(runes), true
	}
	wordStart := len(runes)
	for wordStart > 0 && !unicode.IsSpace(runes[wordStart-1]) {
		wordStart--
	}
	current = string(runes[wordStart:])
	before := string(runes[:wordStart])
	prior = strings.Fields(before[idx:])
	return cmd, prior, current, wordStart, true
}

func (c Client) slashOptionsFor(d dialogue, cmd string, prior []string, current string, cachedFiles func(string) []string) (title string, opts []optionDoc) {
	switch len(prior) {
	case 0:
		if cmd == "/permissions" {
			modes := policy.Permissions(d.provider)
			out := make([]optionDoc, 0, len(modes))
			for _, m := range modes {
				out = append(out, optionDoc{value: m.Name(), desc: "Permission mode for " + d.provider, submit: true})
			}
			return cmd + " options", out
		}
		if list := commandOptions[cmd]; len(list) > 0 {
			return cmd + " options", list
		}
		return "", nil
	case 1:
		switch cmd {
		case "/orch":
			if prior[0] == "mode" {
				return "/orch mode", []optionDoc{
					{"supervisor", "Lead orchestrator decomposes & delegates (default)", true},
					{"direct", "Direct keyword routing to specialist roles", true},
				}
			}
		case "/team":
			switch prior[0] {
			case "use":
				return "/team use <role>", teamRoleOptions(true)
			case "set":
				return "/team set <role>", teamRoleOptions(false)
			}
		case "/compact", "/memory":
			if prior[0] == "auto" {
				return cmd + " auto", []optionDoc{
					{"on", "Enable automatic mode", true},
					{"off", "Disable automatic mode", true},
				}
			}
			if cmd == "/memory" && prior[0] == "import" {
				return "/memory import options", []optionDoc{
					{"--dry-run", "Preview imported notes without saving", true},
					{"--apply", "Fact-check and save imported notes", true},
					{"--no-verify", "Skip fact-checking step", false},
					{"--source", "Limit to one CLI (claude|codex|agy|pi)", false},
				}
			}
		}
	case 2:
		if cmd == "/team" && prior[0] == "set" {
			return "/team set " + prior[1] + " <provider/model>", modelOptionDocs
		}
	case 3:
		if cmd == "/team" && prior[0] == "set" {
			return "/team set effort", effortOptionDocs[1:]
		}
	}

	// Flag-value and repeated-flag completion for /diff and /usage.
	last := prior[len(prior)-1]
	switch cmd {
	case "/diff":
		switch last {
		case "--source":
			return "/diff --source", []optionDoc{
				{"working", "Uncommitted working tree changes", true},
				{"base", "Changes against base branch", true},
				{"commit", "Diff of a specific commit", false},
				{"turn", "Diff of a specific turn", false},
			}
		case "--path":
			if cachedFiles != nil {
				files := filterWorkspaceFiles(cachedFiles(d.dir), current, 12)
				out := make([]optionDoc, len(files))
				for i, p := range files {
					out[i] = optionDoc{value: p, desc: path.Dir(p), submit: true}
				}
				return "/diff --path", out
			}
		}
		if strings.HasPrefix(current, "-") {
			return "/diff flags", diffFlagDocs
		}
	case "/usage":
		if last == "--provider" {
			return "/usage --provider", []optionDoc{
				{"codex", "Codex CLI", true},
				{"claude", "Claude Code", true},
				{"agy", "Antigravity", true},
				{"pi", "Pi", true},
			}
		}
		if strings.HasPrefix(current, "-") {
			return "/usage flags", commandOptions["/usage"]
		}
	}
	return "", nil
}

func teamRoleOptions(submit bool) []optionDoc {
	roles := domain.DefaultTeam()
	out := make([]optionDoc, 0, len(roles))
	for _, r := range roles {
		out = append(out, optionDoc{
			value:  r.ID,
			desc:   shortTarget(r.Primary.Target()) + " · " + r.Label,
			submit: submit,
		})
	}
	return out
}

func (c Client) slashOptionPopup(d dialogue, prefix string, cachedFiles func(string) []string) lineinput.Popup {
	cmd, prior, current, start, ok := slashOptionContext(prefix)
	if !ok {
		return lineinput.Popup{}
	}
	title, opts := c.slashOptionsFor(d, cmd, prior, current, cachedFiles)
	if len(opts) == 0 {
		return lineinput.Popup{}
	}
	q := strings.ToLower(current)
	var items []lineinput.PopupItem
	add := func(o optionDoc) {
		ins := o.value
		if !o.submit {
			ins += " "
		}
		items = append(items, lineinput.PopupItem{
			Label:       o.value,
			Description: o.desc,
			Insert:      ins,
			Submit:      o.submit,
		})
	}
	for _, o := range opts {
		if q == "" || strings.HasPrefix(strings.ToLower(o.value), q) {
			add(o)
		}
	}
	if len(items) == 0 && q != "" {
		for _, o := range opts {
			if strings.Contains(strings.ToLower(o.value), q) {
				add(o)
			}
		}
	}
	if len(items) == 1 && strings.EqualFold(items[0].Label, current) {
		return lineinput.Popup{}
	}
	return lineinput.Popup{Title: title, Start: start, Items: items}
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
