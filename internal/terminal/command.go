// Package terminal parses CLI commands and renders plain terminal text.
// It knows the host contract, not the storage format or provider protocols.
package terminal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

const Help = `hive [dir | prompt]                       Start interactive session (/help inside)
hive -c, --continue [prompt]               Resume most recent thread in project
hive -r, --resume [id|title] [prompt]      Pick or directly resume a thread
hive resume [--last] [--all] [id] [prompt] --all includes other projects
hive fork [--last] [id] [prompt]           Fork from an existing thread
hive -p, --print [prompt]                  Single-turn print mode (reads stdin if omitted)
hive exec [resume] [options] [prompt]      Non-interactive execution
  -C, --cd <path>  -m, --model <name>  --provider codex|claude|agy|pi
  --permission-mode <mode>            plan, default, workspace-write, acceptEdits, auto, bypassPermissions
  --auto                              Start in Auto mode (automatic review)
  --no-persistent                     Disable shadow review and task checks (on by default)
  --persistent                        Also let Guardian decide approval requests
  --dangerous, --dangerously-skip-permissions  Skip all prompts (default for interactive sessions)
  --effort <level>                    Set reasoning effort (see providers --models)
  --orch / --no-orch                  Enable/disable role-based auto routing & delegation
  --file <path>[#Lstart-Lend]         Attach file or line range (repeatable)
  --history-budget <bytes>            Handoff history budget (1024-64000)
  --mcp                               Expose hive MCP tools for current thread
  --verbose                           Show tool details on stderr
  --fork-session   --no-memory        --output-format text|json (-p only)
hive serve [--idle-timeout 30m] [--webhook-listen ADDR] [--remote-listen ADDR]
                                           Start local daemon server
hive serve status | stop                   Check status or stop idle server
hive up [--listen 127.0.0.1:8788]          Start local daemon with remote & MCP HTTP API
hive status                                Show local daemon, service, and remote endpoints
hive pair [--label NAME] [--level LEVEL]   Create a one-time pairing code (read_only|standard|full_access)
hive auth pairing|session|token ...        Manage pairings, active sessions, and scoped tokens
hive environment name|link ...             Name this environment and manage one-way environment links
hive service install|status|restart|uninstall|protect
                                           Manage background OS service (launchd / systemd)
hive rex config | install [--init] [--dry-run] [--dir PATH]
                                           Generate or install Rex init.lua integration
hive doctor [--json]                       Inspect storage, permissions, CLIs, and daemon health
hive policy check|show|settings|templates  Validate and inspect administrator managed policies
hive workflow list|add|show|delete|run|runs|status|approve|pause|resume|cancel
                                           Manage and run durable multi-step workflows
hive providers acp registry|list|add|remove
                                           Manage generic ACP Registry and custom ACP agents
hive schedule list|add|show|edit|pause|resume|run|delete
                                           Manage periodic and one-shot scheduled tasks
hive pr list|watch|unwatch|status|check|link|unlink|create|comment|merge
                                           Monitor, link, and manage pull requests
hive webhook list|add|show|enable|disable|delete|deliveries|test|serve
                                           Manage HMAC-verified webhook triggers
hive providers [--verbose | --json]        Show installed CLIs and capabilities
hive providers --models [--provider NAME] [--refresh] [--json]
                                           List selectable models
hive import --help                         Import past sessions from a CLI
hive skills list|show|enable|disable|check|agents
                                           Manage Agent Skills and AGENTS.md
hive mcp --help                            Manage external MCP servers
hive version                               Show the hive version
hive upgrade [--dry-run] [--json] [name...] Upgrade installed CLIs
hive thread start [options] [path] <prompt>
hive thread send  [options] <id> <prompt>
hive thread list [--project <path>] [--state <state>]
hive thread search [--project <path>] [--exact] <query>
hive thread show <id> | context <id> | compact <id> | clear <id>
hive thread follow <id> <request-id>       Follow an active run until completion
hive thread fork [--at <run-id>] [options] <id> <prompt>
hive thread rewind [--before] [--files] <id> <run-id>
hive thread move <id> <path>               Change thread workspace (files untouched)
hive git status|branches|commits|worktrees <id>
hive worktree prune [--force]              Remove stale child worktrees and hive/child-* branches
hive git diff [--source working|base|commit|turn] [--revision <ref>]
              [--path <path>] [--search <text>] [--ignore-space] <id> [run-id]
hive thread rename <id> <title> | retitle <id>
hive thread pin|unpin|settle|archive|restore <id>
hive thread snooze <id> <duration>         e.g. 30m, 2h, RFC3339, forever, reset
hive thread undo-state <id>                Undo last state change within 5s
hive thread configure [--provider <name>] [--model <name>] <id>
hive thread stop <id> <request-id>         Stop an active run
hive thread status <id>                    Show active run, steerability, and queue count
hive thread steer [--steer-id <name>] <id> <request-id> <message>
hive queue add [options] <id> <prompt>     Enqueue next turn
hive queue list <id>                       List pending queued turns
hive queue edit <id> <request-id> <prompt> Replace queued prompt text
hive queue cancel <id> <request-id>        Cancel a queued turn
hive queue now <id> <request-id>           Move queued turn to front and run
hive queue pause <id> | resume <id>        Pause or resume queue execution
hive usage [id]                            Show latest usage, quota and tokens by model
hive usage --refresh [--provider <name> | --all]  Refresh quota without starting a turn
hive usage --since 24h|7d|30d|90d|all [--model <name>] [id]  Usage by provider and model
hive usage --group-by project|session [--since <period>] [--model <name>] [id]
hive memory list | show <name> | search <query>
hive memory set <name> <text> | remove <name> | undo
hive memory auto on|off                    Toggle automatic project memory updates (default on)
hive memory import [--provider all|claude|codex|agy|pi] [--dry-run] [--no-llm]
                                           Import & fact-check folder memories from CLIs
  --global selects global memory; --if-revision <n> guards against concurrent edits

Workspace options (start):
  --worktree                       Create a dedicated git branch and worktree
  --branch <name> --base <ref>     Branch name and base ref (default HEAD)
  --scratch                        Create a temporary projectless workspace
  --checkpoints                    Capture before/after snapshots for each turn

Turn options (start / send):
  --provider codex|claude|agy|pi   Repeat --provider CLI[/model] on -p/start to compare in worktrees
  --model <name>                   Use Default for provider's built-in default
  --permission-mode <mode>         plan, default, workspace-write, acceptEdits, auto, bypassPermissions
  --file <path>[#Lstart-Lend]      Attach file content (unavailable for queue/new workspaces)
  --request-id <id>                Idempotent request ID
  --memory / --global-memory / --no-memory
  --mcp / --memory-write / --read-threads
  --history-budget <bytes>         Handoff budget (1024-64000, default 64000)
  --detach                         Return immediately after accepting
  --queue                          Enqueue send (cannot combine with --detach)
Use "-" as prompt to read from stdin. thread/queue/usage/memory support --json.
List states: active, running, pinned, settled, snoozed, archived, all.
`

// CommandHelp returns the part of Help about one command. Commands that start
// or resume a conversation share the first part.
func CommandHelp(args []string) string {
	lines, options, _ := strings.Cut(Help, "\n\n")
	group := ""
	if len(args) > 0 {
		group = args[0]
	}
	switch group {
	case "thread", "queue", "git", "memory", "usage", "providers", "serve", "worktree":
	default:
		launch, _, _ := strings.Cut(lines, "hive serve ")
		return launch
	}
	var b strings.Builder
	shown := false
	for line := range strings.Lines(lines + "\n") {
		if strings.HasPrefix(line, "hive ") {
			shown = strings.HasPrefix(line, "hive "+group+" ")
		}
		if shown {
			b.WriteString(line)
		}
	}
	if len(args) > 1 {
		switch group + " " + args[1] {
		case "thread start", "thread send", "thread fork", "queue add":
			b.WriteString("\n" + options)
		}
	}
	return b.String()
}

// ErrorText drops the system call from a file error, which means nothing to
// the user: "statat a.txt: no such file" becomes "a.txt: no such file".
func ErrorText(err error) string {
	text := err.Error()
	if file, ok := errors.AsType[*fs.PathError](err); ok {
		text = strings.Replace(text, file.Error(), file.Path+": "+file.Err.Error(), 1)
	}
	return text
}

// ReloadState carries the live interactive session state needed to seamlessly
// exec an updated hive binary at a safe idle boundary.
type ReloadState struct {
	Dir          string
	ThreadID     string
	Provider     string
	Model        string
	Effort       policy.Effort
	Orch         bool
	NoPersistent bool
	Dangerous    bool
	Plan         bool
	Permission   policy.Permission
}

// Projects resolves paths in the caller's workspace. IsDir recognizes the
// positional directory shortcut without interpreting other text as a path.
type Projects interface {
	IsDir(path string) bool
	Resolve(path string) (string, error)
}

type Client struct {
	catalog                    catalogReader
	modelWatch                 *host.ModelWatch
	now                        func() time.Time
	AutoModels                 bool
	AutoLimits                 func(project, provider string) bool
	Projects                   Projects
	Branch                     func(dir string) string
	Files                      mention.Reader
	Resolve                    func(path string) (string, bool) // follows symlinks, also for a file to be created
	ListFiles                  func(dir string) []string
	SaveRole                   func(ctx context.Context, roleID string, spec *domain.MemberSpec) error
	SaveLanguage               func(ctx context.Context, code string) error
	Checks                     Checks
	Shell                      ShellRunner
	ShellPolicy                ShellPolicyCheck
	Manage                     func(ctx context.Context, kind string, args []string, threadID string, exec host.Executor, out io.Writer) error
	MCPServers                 func(project string) ([]MCPServer, error)
	Connectors                 ConnectorStore
	Interrupts                 <-chan struct{}
	OnREPL                     func(active bool)
	DefaultOrch                bool
	DefaultAutoMemory          bool
	DefaultAutoCompact         bool
	DefaultDangerousPermission bool
	ANSI                       bool
	NoColor                    bool
	Raw                        func() (func(), error)
	Width                      func() int
	Height                     func() int
	CopySelection              func(string)
	Resize                     <-chan struct{}
	HasInput                   func() bool
	IsFile                     func(path string) bool
	Capabilities               func(string) agent.Capabilities
	Activity                   string
	Verbose                    bool
	HideThinking               bool
	project                    string // of the open conversation, for its settings
	late                       *lateTranslations
	OnSteps                    func([]activity.Step)
	ReloadIfUpdated            func(ReloadState) error
	ReloadNotice               bool
	ResumeToken                string
	ResumePID                  int
	ResumeBin                  string
	Settings                   func() (domain.Settings, error)
	Connect                    func(context.Context, bool) (host.Executor, error)
	API                        host.Executor
	In                         io.Reader
	Out, Err                   io.Writer
	Interactive                bool
}

func (c Client) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Resolve only after parsing. A bad --detach option or a prompt containing
// "--queue" must not start a new process.
func (c *Client) bind(ctx context.Context, persistent bool) error {
	if c.Connect == nil {
		return nil
	}
	server, err := c.Connect(ctx, persistent)
	if err == nil {
		c.API = server
	}
	return err
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func commandFlags(name string, machine *bool) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(machine, "json", false, "")
	return f
}

func parseCommand(projects Projects, in io.Reader, args []string, opts *clientOptions) (host.Request, bool, error) {
	if len(args) > 0 && args[0] == "usage" {
		return usageRequest(args[1:], "", false, "")
	}
	if len(args) < 2 {
		return host.Request{}, false, errLaunch
	}
	group, op, tail := args[0], args[1], args[2:]
	switch op {
	case "help", "-h", "-help", "--help":
		return host.Request{}, false, flag.ErrHelp
	}
	switch group {
	case "providers":
		if op == "--models" {
			return modelRequest(projects, tail)
		}
	case "memory":
		return parseMemory(projects, in, op, tail)
	case "git":
		return parseInspection(op, tail, "")
	case "queue":
		if op == "add" {
			return parseThread(projects, in, "send", tail, true, opts)
		}
		return parseQueue(in, op, tail)
	case "thread":
		return parseThread(projects, in, op, tail, false, opts)
	}
	return host.Request{}, false, errLaunch
}

func (c Client) Run(ctx context.Context, args []string) int {
	var err error
	machine := false
	var q host.Request
	if len(args) == 0 || (args[0] != "thread" && args[0] != "memory" && args[0] != "usage" && args[0] != "queue" && args[0] != "git" && args[0] != "providers") {
		q, machine, err = c.start(ctx, args)
	} else {
		var opts clientOptions
		q, machine, err = parseCommand(c.Projects, c.In, args, &opts)
		c.Verbose = opts.verbose
		if err == nil {
			err = c.bind(ctx, q.Detach || q.Op == host.Enqueue || q.Op == host.ChangeQueue && (q.Change.Action == "now" || q.Change.Action == "resume"))
		}
		if err == nil && len(opts.files) != 0 {
			q.Submit.Files, err = c.threadFiles(ctx, q.Submit, opts.files)
		}
	}
	if err == nil && q.Op == host.Compare {
		var code int
		code, err = c.compare(ctx, q, machine)
		if err == nil {
			return code
		}
	}
	if err == nil && q.Op != "" {
		var r host.Response
		r, err = c.call(ctx, q, machine, nil)
		if err == nil && !machine && isLatestUsage(q) {
			c.showTotals(ctx, q.Thread)
		}
		if err == nil && r.Steered != nil && r.Steered.Delivery != agent.Accepted && r.Steered.Delivery != agent.Queued {
			return 1
		}
		if err == nil && r.Outcome != nil {
			switch r.Outcome.Turn.Status {
			case domain.Interrupted:
				return 130
			case domain.Failed:
				return 1
			}
		}
	}
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(c.Out, CommandHelp(args))
		return 0
	}
	if machine {
		_ = json.NewEncoder(c.Err).Encode(map[string]string{"error": ErrorText(err)})
	} else {
		fmt.Fprintln(c.Err, "hive:", Safe(ErrorText(err)))
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}

func split(s string) (string, string) {
	k, v, _ := strings.Cut(s, " ")
	return k, strings.TrimSpace(v)
}
