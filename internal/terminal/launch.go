package terminal

import (
	"context"
	"errors"
	"flag"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// launch normalizes the interactive and print forms before either sends input.
// A resume selector always refers to a durable hive thread, never a native ID.
type launch struct {
	fileArgs                                   fileFlags
	files                                      mention.Batch
	choices                                    []string
	plan                                       bool
	dangerous                                  bool
	persistent, noPersistent                   bool
	orch                                       bool
	noOrch                                     bool
	explicitTarget                             bool
	verbose                                    bool
	initialPermission                          policy.Permission
	budget                                     int
	mcp                                        bool
	permission                                 policy.Permission
	effort                                     policy.Effort
	dir, provider, model, selector, prompt     string
	resume, last, all, fork, print, json, skip bool
	selected                                   domain.Thread
}

var errLaunch = errors.New("invalid arguments (run hive --help for usage)")

func parseLaunch(projects Projects, args []string) (launch, error) {
	var l launch
	if len(args) > 0 && args[0] == "exec" {
		l.print = true
		args = args[1:]
	}
	if len(args) > 0 && (args[0] == "resume" || args[0] == "fork") {
		l.resume, l.fork = true, args[0] == "fork"
		args = args[1:]
	}
	var fields []string
	var path string
	// Iterate the original tail exactly once. A flag value belongs to its
	// option even if it begins with a dash or names a subcommand.
	valueAt := -1
	for i, a := range args {
		if i == valueAt {
			continue
		}
		if a == "--" {
			fields = append(fields, args[i+1:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			fields = append(fields, a)
			continue
		}
		opt, val, inline := strings.Cut(a, "=")
		switch opt {
		case "--file", "--history-budget", "--permission-mode", "--effort", "--provider", "--model", "-m", "-C", "--cd", "--output-format":
			if !inline && i+1 < len(args) {
				valueAt = i + 1
				val = args[valueAt]
			}
			if val == "" {
				return l, errLaunch
			}
			switch opt {
			case "--file":
				if err := l.fileArgs.add(val); err != nil {
					return l, err
				}
			case "--history-budget":
				n, err := strconv.Atoi(val)
				if err != nil || n == 0 || l.budget != 0 {
					return l, errLaunch
				}
				if l.budget, err = domain.HistoryBudget(n); err != nil {
					return l, err
				}
			case "--permission-mode":
				if l.permission != "" || l.plan {
					return l, errLaunch
				}
				if val == "plan" {
					l.plan = true
				} else {
					l.permission = policy.Permission(val)
				}
			case "--effort":
				if l.effort != "" {
					return l, errLaunch
				}
				eff := policy.Effort(val)
				if err := eff.Validate(); err != nil {
					return l, err
				}
				l.effort = eff
			case "--provider":
				l.choices = append(l.choices, val)
				l.explicitTarget = true
			case "-m", "--model":
				l.model = val
				l.explicitTarget = true
			case "--cd", "-C":
				path = val
			case "--output-format":
				if val != "json" && val != "text" {
					return l, errLaunch
				}
				l.json = val == "json"
			}
		case "-r", "--resume":
			if l.resume || inline && val == "" {
				return l, errLaunch
			}
			l.resume, l.selector = true, val
		default:
			if inline {
				return l, errLaunch
			}
			switch opt {
			case "-h", "-help", "--help":
				return l, flag.ErrHelp
			case "-c", "--continue":
				if l.resume {
					return l, errLaunch
				}
				l.resume, l.last = true, true
			case "--last":
				if !l.resume {
					return l, errLaunch
				}
				l.last = true
			case "--all":
				l.all = true
			case "--fork-session":
				l.fork = true
			case "-p", "--print":
				l.print = true
			case "--json":
				l.json = true
			case "--verbose":
				l.verbose = true
			case "--mcp":
				l.mcp = true
			case "--no-memory":
				l.skip = true
			case "--auto":
				if l.permission != "" || l.plan {
					return l, errLaunch
				}
				l.permission = policy.Auto
			case "--persistent", "--no-persistent":
				l.persistent, l.noPersistent = opt == "--persistent", opt == "--no-persistent"
			case "--dangerous", "--dangerously-skip-permissions":
				if l.permission != "" || l.plan {
					return l, errLaunch
				}
				l.permission = policy.Bypass
				l.dangerous = true
			case "--orch":
				l.orch = true
			case "--no-orch":
				l.noOrch = true
			default:
				return l, errLaunch
			}
		}
	}
	if len(l.choices) > 1 {
		if len(l.fileArgs) != 0 {
			return l, domain.ErrAttachmentWorkspace
		}
		if !l.print || l.resume || l.model != "" {
			return l, errLaunch
		}
	} else if len(l.choices) == 1 {
		var e error
		l.provider, l.model, e = singleTarget(l.choices[0], l.model)
		if e != nil {
			return l, e
		}
		l.choices = nil
	}
	if !l.resume && (l.all || l.fork) || l.last && l.selector != "" || l.json && !l.print {
		return l, errLaunch
	}
	if l.resume && !l.last && l.selector == "" && len(fields) > 0 {
		l.selector, fields = fields[0], fields[1:]
		if l.selector == "" {
			return l, errLaunch
		}
	}
	if len(fields) > 1 {
		return l, errLaunch
	}
	if len(fields) > 0 {
		l.prompt = fields[0]
		if !l.resume && !l.print && path == "" {
			if projects.IsDir(l.prompt) {
				path, l.prompt = l.prompt, ""
			} else if strings.HasPrefix(l.prompt, "/") || strings.HasPrefix(l.prompt, "./") || strings.HasPrefix(l.prompt, "../") {
				return l, errors.New("invalid directory (you can also pass -C <path>)")
			}
		}
	}
	var err error
	l.dir, err = projects.Resolve(path)
	return l, err
}

func (l launch) planning() bool {
	return l.plan || l.selected.Plan && l.permission == ""
}

func (l launch) request() host.Request {
	l.model, l.effort = domain.ModelEffort(l.provider, l.model, l.effort)
	s := usecase.Submit{Files: l.files, Plan: l.planning(), MCP: l.mcp, HistoryBudget: l.budget, Permission: l.permission, Effort: l.effort, Key: newID(), Text: l.prompt, Provider: l.provider, Model: l.model, SkipMemory: l.skip}
	switch {
	case l.fork:
		s.Parent = l.selected.ID
	case l.resume:
		s.Thread = l.selected.ID
		s.ExpectedPermission = policy.Permission(l.selected.Permission.Name())
	default:
		s.Project = l.dir
		s.ExpectedPermission = l.initialPermission
	}
	if len(l.choices) > 1 {
		return host.Request{Op: host.Compare, Submit: s, Choices: l.choices}
	}
	return host.Request{Op: host.Send, Submit: s}
}

func (c *Client) start(ctx context.Context, args []string) (host.Request, bool, error) {
	l, err := parseLaunch(c.Projects, args)
	if err != nil {
		return host.Request{}, l.json, err
	}
	c.Verbose = l.verbose
	if !l.print && !c.Interactive {
		return host.Request{}, false, errors.New("interactive TTY required (use hive -p for non-interactive runs)")
	}
	if err = c.bind(ctx, !l.print); err != nil {
		return host.Request{}, l.json, err
	}
	in := lineinput.New(c.In, c.Err)
	if l.resume {
		l.selected, err = c.selectThread(ctx, l, in)
		if err != nil || l.selected.ID == "" {
			return host.Request{}, l.json, err
		}
		l.dir = l.selected.Project
	} else if c.Settings != nil && len(l.choices) == 0 {
		defaults := c.settings(!l.print).Choose(l.dir, l.provider)
		l.provider = defaults.Provider
		if l.model == "" {
			l.model = defaults.Model
		}
		l.initialPermission = policy.Permission(defaults.Permission.Name())
	}
	if len(l.choices) == 0 && (l.permission != "" || l.planning()) {
		name := l.provider
		if name == "" {
			name = l.selected.Target.Provider
		}
		if name == "" {
			name = "codex"
		}
		if l.planning() && !c.supportsPlan(name) {
			return host.Request{}, l.json, usecase.ErrPlanUnavailable
		}
		if err := l.permission.Validate(name); err != nil {
			return host.Request{}, l.json, err
		}
	}
	if len(l.fileArgs) > 0 {
		dir := l.dir
		if l.resume {
			dir = l.selected.Dir()
		}
		l.files, err = l.fileArgs.read(ctx, c.Files, dir)
		if err != nil {
			return host.Request{}, l.json, err
		}
	}
	if l.print {
		if l.prompt == "" || l.prompt == "-" {
			if c.Interactive {
				return host.Request{}, l.json, errors.New("-p requires a prompt argument or piped stdin")
			}
			l.prompt, err = content(c.In, "-")
			if err != nil {
				return host.Request{}, l.json, err
			}
		}
		if strings.TrimSpace(l.prompt) == "" {
			return host.Request{}, l.json, errors.New("prompt is empty")
		}
		return l.request(), l.json, nil
	}
	return host.Request{}, false, c.repl(ctx, l, in)
}

func (c Client) ensureDefaultAutoMemory(ctx context.Context, project string) {
	if !c.DefaultAutoMemory || c.API == nil || project == "" || !domain.ValidProject(project) {
		return
	}
	res, err := c.API.Call(ctx, host.Request{Op: host.Notes, Project: project}, host.Events{})
	if err != nil || res.Memory == nil {
		return
	}
	if res.Memory.AutoSince == 0 && !res.Memory.AutoDisabled {
		_, _ = c.API.Call(ctx, host.Request{Op: host.AutoMemory, Project: project, Enable: true}, host.Events{})
	}
}
