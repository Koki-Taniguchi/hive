# hive

[![CI](https://github.com/Koki-Taniguchi/hive/actions/workflows/ci.yml/badge.svg)](https://github.com/Koki-Taniguchi/hive/actions/workflows/ci.yml)

**Multi-CLI coding agent orchestrator in a single zero-dependency Go binary.**

Run **Claude Code**, **Codex**, **Antigravity**, and **Pi** from one terminal — with role-based automatic model routing, unified conversation history & context compaction, shared project memory with 2-layer fact-checking, git worktree isolation, MCP bridging, and durable automation.

[日本語版 README](README.ja.md) · [Usage Guide](docs/usage.md) · [Architecture](docs/architecture.md) · [Development & Testing](docs/development.md) · [BSD-3-Clause](LICENSE)

---

## Why hive?

Different coding CLIs and models shine at different tasks — frontier reasoning for planning & review, coding models for implementation, fast low-cost models for search, strong prose models for docs. Switching tools normally splits your conversation history, sessions, and memory across four silos.

**hive owns the conversation, sessions, and memory as the single source of truth**, while orchestrating each installed CLI cleanly underneath:

- **Role-Based Orchestration (ON by default)** — Automatically routes each turn and delegates subtasks across specialist roles (`orchestrator`, `coding`, `review`, `writer`, `search`, `fast`) with per-role reasoning effort and automatic quota/availability fallback.
- **Unified Sessions & Context Compaction** — Switch CLIs mid-thread seamlessly, resume any thread with `hive --resume <id>` (printed on exit), and compact long threads with the configurable `compactor` role (aligned with `orchestrator` by default).
- **Live input and local commands** — Send a follow-up during a response, or use `! <command>` while idle to attach a local result to your next question.
- **Shared Project Memory & 4-CLI Fact-Checked Import** — Per-folder auto-memory is enabled by default (opt out per folder with `/memory auto off`). Import existing memories, sessions, and repo docs (`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`, `.pi/*.md`) from all 4 CLIs with 2-layer fact-checking (local workspace path/Makefile/symbol verification + LLM code verification).
- **Git Worktrees, Checkpoints & Rewind** — Run isolated branches per thread, compare multiple models side-by-side in separate worktrees, inspect colorized diffs, and rewind turns or files safely.
- **Post-Turn Checks with hk** — Run [hk](https://hk.jdx.dev) or any command after each turn that changes files. Failures go back to the same thread for up to 3 repair turns. Allow it once per project with `/check on`.
- **MCP Gateway, Automation & Remote Access** — Manage MCP servers for every CLI in one place (the CLIs do not load their own), allow Claude connectors and Codex apps for every CLI through `/mcp`, expose an external MCP HTTP/SSE endpoint, schedule recurring tasks, monitor PRs, trigger HMAC-verified webhooks, run durable multi-step workflows, enforce fail-closed managed policies ([what is enforced](docs/usage.md#管理ポリシーhive-policy)), and run as a background OS service (`launchd` / `systemd`).
- **Open Standards (`AGENTS.md` & Agent Skills)** — Automatically loads hierarchical `AGENTS.md` / `AGENTS.override.md` instructions and discovers **Agent Skills** (`SKILL.md` under `.agents/skills`, `.hive/skills`, `.claude/skills`, or the same folders and `.codex/skills` in your home directory) across all CLIs, turns them on or off with `hive skills enable|disable`, with progressive disclosure and `$skill-name` / `/skill <name>` invocation.
- **Native Rex Integration (`OSC 7501` / `OSC 7577` & `hive rex`)** — Reports live turn status, step progress, approval/question blocks, and parallel worker states via Program Status Protocol (`OSC 7501`), supports automatic session restoration via Program Resume Protocol (`OSC 7577`), and ships a ready-to-use Lua module (`hive rex install --init`) with resume trust rules, command palette thread picker, workspace layouts, and a one-shot Hive key mode.
- **Zero External Dependencies** — Built strictly on the **Go 1.27.5 standard library** (`go.mod` has zero third-party dependencies, single standalone binary).

---

## Installation

Supports **macOS** and **Linux**. Install the CLIs you use (`claude`, `codex`, `agy`, `pi`) and sign in where required.
For a keyless local Pi model, register it in `models.json` with a loopback URL and select it explicitly, for example with `hive --provider pi --model local/demo`.

### Homebrew (recommended)

```sh
brew install Koki-Taniguchi/tap/hive
```

### Go Install

```sh
go install github.com/Koki-Taniguchi/hive/cmd/hive@latest
```

### Build from Source

Requires Go 1.27.5, `make`, and Git (with SHA-256 repository support):

```sh
git clone https://github.com/Koki-Taniguchi/hive.git
cd hive
make build
ln -sfn "$PWD/bin/hive" ~/.local/bin/hive
```

Verify installed CLIs and capabilities:

```sh
hive providers
hive skills list
```

---

## Quick Start

Start an interactive session in any project directory:

```sh
cd /path/to/your/project
hive
```

By default, interactive sessions start with **role-based orchestration** (`✦ orch`), **per-project auto-memory**, and **DANGEROUS mode** (all approval prompts skipped). Non-interactive commands (`hive -p`, `hive exec`, `hive thread`, queues, schedules, webhooks) keep their standard permission defaults. To opt out of DANGEROUS mode in interactive sessions, pass `hive --permission-mode default`, run `/dangerous off`, or set `"permission_mode": "default"` for any CLI under `defaults.providers.<cli>` in `~/.hive/userdata/settings.json`. Pin a specific CLI/model anytime with `--provider`, `-m`, or `/model`:

```sh
hive --provider agy -m gemini-4-carbon --effort low
hive --provider claude -m fable --effort high
hive --provider claude -m opus      # Pin Claude Opus (pauses auto-orchestration)
hive --no-orch                      # Start without orchestration
hive -c                             # Continue the most recent thread in this folder
hive --resume <thread-id>           # Resume a specific thread directly
hive --permission-mode default      # Start with approval prompts (opt out of DANGEROUS)
hive --auto                         # Start in Auto permission mode
hive --no-persistent                # Turn off shadow review and task checks
hive --persistent                   # Also let Guardian decide clear approval requests
hive -p --dangerous 'Run tests'     # Skip approval prompts in non-interactive print mode
```

Open `/model` and search for `carbon` or `fable` across providers. Choose a reasoning level separately with `/effort`. The picker, command completion, and `/team set` use the same catalog.

Hive refreshes the catalog hourly and when it detects a CLI update. Opening `/model` or `/team` also fetches fresh data in the background while cached choices remain available. Use `/model --refresh agy` to wait for a specific CLI. Set `HIVE_MODEL_AUTO_REFRESH=0` to disable automatic lookups.

When you exit a session (`Ctrl+C` while idle or `/exit`), hive prints the resume command:

```text
Resume this session with:
hive --resume <thread-id>
```

---

## Role-Based Orchestration & Compaction

Inspect or customize the specialist roster with `/team`:

| Role | Default Primary | Default Effort | Purpose |
| --- | --- | --- | --- |
| `orchestrator` | `codex/gpt-6.3-astra` | `xhigh` | Planning, decomposition, delegation, synthesis |
| `compactor` | *(inherits `orchestrator`)* | `xhigh` | LLM context compaction summary for `/compact` |
| `planner` | *(inherits `orchestrator`)* | `xhigh` | Draft conversation goals and suggest revisions (read-only) |
| `coding` | `agy/gemini-4-neon` | `high` | Feature implementation, refactoring, debugging, tests |
| `review` | `codex/gpt-6.3-astra` | `xhigh` | Diff review, bug hunting, security & architecture audit |
| `writer` | `agy/gemini-4-hydrogen` | `medium` | Docs, READMEs, reports, structured prose |
| `search` | `agy/gemini-4-hydrogen` | `low` | Web search, doc lookup, lightweight research |
| `fast` | `claude/claude-haiku-5-5` | `low` | Quick questions and low-latency tasks |

```text
/team                                      # View active roster & fallbacks
/team set coding claude/opus high          # Override & persist a role
/team set orchestrator claude/opus xhigh   # Also updates compactor & planner unless overridden
/team set compactor claude/haiku low       # Customize compaction model independently
/team set planner claude/haiku low         # Customize goal planner model independently
/compact                                   # Summarize & compact context via compactor
/compact --boundary                        # Deterministic boundary-only compaction
/compact auto on|off [50-99]               # Toggle auto-compaction (ON by default at 80%)
/orch on | off                             # Toggle automatic routing & delegation
/effort                                    # Choose a supported reasoning level
```

In interactive mode, Persistent Guardian drafts a goal from your first task. If the scope changes, it can suggest a revision and explain why. Review it with `/goal`, then use `/goal accept` or `/goal reject` when idle. The current goal stays in effect until you accept a change. Newer requests take precedence.

The read-only `planner` receives your message and the current goal in a separate model call. It can use a different provider and consumes tokens even with `/orch off`. Use `/goal clear` to stop drafting for this conversation or `--no-persistent` to disable automatic checks at startup.

---

## Interactive Slash Commands

| Command | Description |
| --- | --- |
| `/resume [id\|title]` | Pick or resume a thread (`--all` includes other projects) |
| `/model [cli/model]` | Search across CLIs and select a model (`/model --refresh agy` updates Antigravity) |
| `/orch` · `/team` · `/effort` | Manage role routing, specialist roster, and reasoning effort |
| `/compact [--boundary]` | Compact prior turns into a continuation summary |
| `/clear` · `/new` · `/worktree` | Start a fresh session or isolated git worktree branch |
| `/mention path[#Lstart-Lend]` | Attach a file or exact line range to your next prompt |
| `/permissions` · `/auto` · `/dangerous` | Switch permission modes (`Shift+Tab` cycles modes inline) |
| `/persistent [on\|off\|status\|rule <text>]` | Shadow review and task checks (on by default). Approval prompts keep their existing behavior unless you start with `--persistent`. |
| `/goal [status\|accept\|reject\|set <text>\|check\|clear]` | View or edit the goal and review proposed changes. Goals and pending proposals survive compaction and resume. |
| `/plan [text]` | Enter read-only plan mode |
| `/memory [list\|auto on\|off\|import\|undo]` | Inspect, configure, or fact-check & import folder memories |
| `/mcp [login\|enable\|disable\|add] …` | Pick an MCP server to sign in, sign out, enable or disable, or allow Claude connectors and Codex apps |
| `/skills [list\|show\|check\|agents]` · `/skill <name>` | Inspect `AGENTS.md` / Agent Skills or invoke a skill (`$name`) |
| `/diff` · `/git` · `/fork` · `/rewind` | Inspect diffs, branch conversations, or rewind turns/files |
| `/check [on [command]\|off]` | Run `hk check` or your own command after turns that change files |
| `/status` · `/usage` | Check runs, context, tokens per model for the last 24 hours, 7 days and 30 days, and the latest known limits for Claude, Codex and Antigravity. Refresh with `/usage --refresh --all`. |
| `/draft save\|pop` | Stash or restore your in-progress draft and file mentions |
| `/bg` · `/follow` · `/stop` · `/steer` · `/queue` · `/busy` | Run turns in background, steer active runs, manage turn queue and busy-input mode |
| `! <command>` · `/shell [--show N\|--remove N\|--clear]` | Run a local `/bin/sh` command (2m limit, `Ctrl+C` to abort) in the working directory and send its output to the agent, which answers or goes on with its work |
| `/language [code\|none]` | Replace live reasoning with a translation from the `fast` role as soon as it is ready, even after it scrolls off the screen or the turn ends (off by default) |
| `/btw [question]` | Ask about the conversation or the running work without stopping it. Without a question, reopen the last answer |
| `/schedule` · `/pr` · `/webhook` | Manage scheduled tasks, PR watchers, and HMAC webhooks |
| `/help [all]` · `/exit` | Show commands or exit |

The status bar shows time to reset when available and space permits. `/usage` includes local reset times and countdowns. Hive checks Antigravity quotas in the background. Set `HIVE_LIMITS_AUTO_REFRESH=0` to disable these checks.

Use `hive usage --since all` for totals by CLI, model and profile. Add `--group-by project` or `--group-by session` to split the totals, or `--json` to export them.

Press `Enter` during a response to queue a follow-up. After about a second, Hive sends it to the active Codex or Pi turn when supported. Other CLIs receive it on the next turn. Use `/busy queue` to always wait for the next turn. Hive avoids automatic retries when delivery is uncertain.
Press `↑` on the first line of the input to edit all queued messages as one text, then `Enter` to requeue or `Esc` to discard them. On any other line `↑` moves up. `Ctrl+C` stops the current turn and sends the remaining messages together.

Type `/btw <question>` to ask something, even during a response. A card takes the place of the input and shows the answer as it is written, while the turn goes on above it. `Esc` closes the card, `↑` `↓` scroll, `←` `→` step through earlier answers, `c` copies the answer and `f` sends the question to the conversation instead. A separate read-only run of the same model answers from the conversation, the current checklist, recent actions, the reply so far and your latest side questions. Claude and Codex can also read files in the workspace. The running turn is not stopped, steered or delayed. The question and answer are not added to the conversation, and `/usage` does not count their tokens. Answer a pending approval or question first.

If Claude, Codex or Pi loses its network connection, Hive keeps the turn running and reconnects. It waits 2 seconds, doubles the wait up to 5 minutes, and gives up after 2 hours without progress. A retry after partial work starts a new CLI session with a record of what was already done. Press `Ctrl+C` to stop waiting. If a CLI reports an internal error while it starts, before it receives your message, Hive retries in a new process after 0.5 and 2 seconds.

While idle, type `!` to switch the input box to shell mode, then a command such as `git status --short`. Hive runs it with non-interactive `/bin/sh` in the current workspace and sends the command, bounded stdout, stderr and the exit code to the agent as your message. The agent goes on with its work or explains the result. `Backspace` or `Esc` on an empty command leaves shell mode. Press `Ctrl+C` to cancel a command without sending anything, or let the two-minute timeout expire. The output is saved with the conversation, and secret masking is best effort. If sending fails, the output goes with your next prompt. Inspect it with `/shell --show 1` or discard it with `/shell --clear`.

Type `!` yourself before pasting a command. Hive asks for confirmation for pasted commands and outside DANGEROUS mode. Hive blocks local execution from the queue, in plan mode, or when managed policy forbids it. Use `\!` to send a literal leading exclamation mark.

Drag across Hive text to copy it on release in terminals supporting OSC 52. Scroll the wheel to inspect previous output and press `Esc` to return to live output. Set `HIVE_COPY_ON_SELECT=0` to use the terminal's native mouse selection and scrolling. Hive leaves terminal preferences unchanged.

---

## Shared Memory & 4-CLI Fact-Checked Import

Interactive sessions enable project memory in `~/.hive` by default. Agents can update and consolidate automatic notes during a session. Manual and imported notes are protected. Use `/memory undo` to undo the last edit or `/memory auto off` to disable automatic updates for this project.

To migrate existing project knowledge from **Claude Code**, **Codex**, **Antigravity**, and **Pi** into hive — with **2-layer fact-checking** against your current codebase:

```sh
# Preview discovered candidates and local workspace checks (no writes)
hive memory import --dry-run

# Collect from all 4 CLIs, verify against real files/Makefile/symbols + LLM code check, save verified notes
hive memory import

# Filter specific CLIs or skip LLM check (local workspace verification only)
hive memory import --provider claude,codex --no-llm

# Review or roll back
hive memory list
hive memory undo
```

---

## CLI & Automation Commands

```sh
# Non-interactive single-turn execution & model comparison
hive -p 'How do I run the unit tests?'
hive -p --file 'main.go#L1-L40' 'Explain this entry point'
hive -p --provider codex --provider claude 'Propose a refactoring plan'

# Worktrees, history & session import
hive thread start --worktree 'Investigate flaky tests on an isolated branch'
hive import --provider codex --list

# Automation: schedules, PR monitoring, webhooks, durable workflows
hive schedule list
hive pr watch https://github.com/owner/repo/pull/123 --thread THREAD_ID
hive webhook add --name ci --prompt 'Triage CI failure'
hive workflow list

# Background OS daemon, remote pairing, external MCP server, policy & health
hive service install && hive doctor
hive rex install --init && rex config check && rex config reload
hive up && hive pair --level standard && hive mcp url
hive policy check
hive upgrade --dry-run
```

---

## Rex Integration

`hive` integrates directly with [Rex](https://www.superlogical.com/rex/docs):

- **Program Status Protocol (`OSC 7501`)** — Automatically reports `working` (with step progress percentage), `blocked` (`kind=permission` / `kind=question`), `done`, `error`, and `idle` states to Rex tabs, session picker, and the Activity sidebar (`Cmd+.`), including per-subagent child records (`id=worker/<n>`) while parallel workers run.
- **Program Resume Protocol (`OSC 7577`)** — Automatically reports authenticated `hive --resume <thread-id>` commands (and `cwd`) when `OSC7577_TOKEN` is present, strips the token from child processes, and clears the record only on explicit user exit (`/exit`, idle `Ctrl+C`, `EOF`) so restarts bring every hive pane back intact.
- **Rex Lua Module (`hive rex`)** — Generate or install `~/.config/rex/hive.lua`:

```sh
# Preview the generated Lua module
hive rex config

# Install ~/.config/rex/hive.lua and add require("hive") to ~/.config/rex/init.lua
hive rex install --init
rex config check && rex config reload
```

The installed module configures:
- `resume.trust.hive` & `resume.trust.hive_idle` (preserving `HIVE_HOME` and safe flags)
- Command palette actions: **Hive: Open Split Pane** (`hive_split`), **Hive: Resume Thread…** (`hive_resume` with `rex.ui.pick`), **Hive: Open Workspace Tab** (`hive_workspace`), **Hive: New Worktree Session…** (`hive_worktree`), and **Hive: Ask About Focused Pane…** (`hive_ask_pane`)
- One-shot key mode `hive` on `Option+Cmd+H` (`n` split, `r` resume picker, `w` workspace tab, `t` worktree, `a` ask about focused pane, `q`/`Esc` exit)

### Route CI failures and review feedback

In an existing conversation on the PR branch, run `/pr watch --fix`. Hive detects the PR and makes the current thread responsible for fixes. To send work to another thread in the same project, use `/pr watch PR_URL --fix --owner THREAD_ID --max-attempts 2`. The parent owns the watch. Its delegated child can receive fixes.

Hive checks the owner's local branch and commit against the PR before handing off failing checks and outstanding review feedback. It waits for busy owners, ignores resolved or outdated inline comments, and asks the owner to test the fix locally. The default limit is three handoffs per watch. Hive records passing checks on a subsequent poll. The watch grants no additional permissions to publish or merge.

Use `/pr check WATCH_ID` to poll now, `/pr status WATCH_ID` to inspect the owner, attempts and verification, and `/pr unwatch WATCH_ID` to stop. Repair uses authenticated `gh` access to checks and review threads. Omit `--fix` for standard notifications.

One server runs per `HIVE_HOME` (default `~/.hive`). It polls every two minutes while running. The auto-started server exits after 30 idle minutes. Use `hive serve` or the installed service for continuous monitoring. With `HIVE_NO_SERVER=1`, use manual checks.

---

## Architecture & Quality

- **Stdlib-only Go 1.27.5** with strict compile-time dependency boundaries enforced by [`internal/architecture/boundary_test.go`](internal/architecture/boundary_test.go).
- **High test rigor**:
  - `make unit` & `make coverage-unit`: at least **95% statement coverage** enforced overall and for each core package.
  - `make contract`: storage contract suite against both in-memory and durable disk journals.
  - `make race`: every test under the race detector.
  - `make vet && make build`: zero warnings, single static binary (`CGO_ENABLED=0`).

---

## License

[BSD-3-Clause](LICENSE)
