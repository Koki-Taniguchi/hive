package terminal

import (
	"errors"
	"io"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func parseThread(projects Projects, in io.Reader, op string, args []string, enqueue bool, opts *clientOptions) (q host.Request, machine bool, err error) {
	fork := op == "fork"
	if fork {
		op = "start"
	}
	f := commandFlags(op, &machine)
	var choices []string
	var dir string
	switch op {
	case "start", "send", "follow", "context", "show":
		f.BoolVar(&opts.verbose, "verbose", false, "")
	}
	if fork {
		f.StringVar(&q.Submit.AtTurn, "at", "", "")
	}
	if op == "rewind" {
		f.BoolVar(&q.Rewind.Before, "before", false, "")
		f.BoolVar(&q.Rewind.Files, "files", false, "")
	}
	if op == "start" {
		f.BoolVar(&q.Submit.Worktree, "worktree", false, "")
		f.BoolVar(&q.Submit.Scratch, "scratch", false, "")
		f.BoolVar(&q.Submit.Checkpoints, "checkpoints", false, "")
		f.StringVar(&q.Submit.Branch, "branch", "", "")
		f.StringVar(&q.Submit.Base, "base", "", "")
	}
	switch op {
	case "list", "search":
		f.StringVar(&dir, "project", "", "")
		if op == "list" {
			f.StringVar(&q.Query.State, "state", "", "")
		} else {
			f.BoolVar(&q.Query.Exact, "exact", false, "")
		}
	case "steer":
		f.StringVar(&q.Submit.Key, "steer-id", "", "")
	case "start", "send":
		f.Func("file", "", opts.files.add)
		f.StringVar(&q.Submit.Key, "request-id", "", "")
		f.Func("permission-mode", "", func(value string) error {
			if value == "" || q.Submit.Permission != "" || q.Submit.Plan {
				return errLaunch
			}
			if value == "plan" {
				q.Submit.Plan = true
			} else {
				q.Submit.Permission = policy.Permission(value)
			}
			return nil
		})
		f.BoolVar(&q.Submit.IncludeMemory, "memory", false, "")
		f.BoolVar(&q.Submit.IncludeGlobal, "global-memory", false, "")
		f.BoolVar(&q.Submit.SkipMemory, "no-memory", false, "")
		f.BoolVar(&q.Submit.MCP, "mcp", false, "")
		f.BoolVar(&q.Submit.WriteMemory, "memory-write", false, "")
		f.BoolVar(&q.Submit.ReadThreads, "read-threads", false, "")
		f.BoolVar(&q.Submit.ForceHandoff, "handoff", false, "")
		f.IntVar(&q.Submit.HistoryBudget, "history-budget", 0, "")
		if !enqueue {
			f.BoolVar(&q.Detach, "detach", false, "")
			if op == "send" {
				f.BoolVar(&enqueue, "queue", false, "")
			}
		}
		fallthrough
	case "configure":
		f.Func("provider", "", func(v string) error {
			if v == "" {
				return errLaunch
			}
			choices = append(choices, v)
			return nil
		})
		f.StringVar(&q.Model, "model", "", "")
	}

	if err = f.Parse(args); err != nil {
		return
	}
	if len(choices) > 1 {
		if op != "start" || fork || q.Model != "" || q.Submit.Scratch || q.Submit.Branch != "" {
			return q, machine, errLaunch
		}
		q.Choices = choices
	} else if len(choices) == 1 {
		q.Provider, q.Model, err = singleTarget(choices[0], q.Model)
		if err != nil {
			return
		}
	}
	n := f.NArg()
	switch op {
	case "start", "send":
		if n < 1 || n > 2 || op == "send" && n != 2 {
			return q, machine, errLaunch
		}
		q.Op = host.Send
		if enqueue {
			if q.Detach {
				return q, machine, errors.New("cannot combine --queue with --detach")
			}
			q.Op = host.Enqueue
		}
		if len(q.Choices) > 1 {
			q.Op = host.Compare
		}
		c := &q.Submit
		if len(opts.files) > 0 {
			if enqueue {
				return q, machine, usecase.ErrAttachmentDelivery
			}
			if c.Worktree || c.Scratch || q.Op == host.Compare {
				return q, machine, domain.ErrAttachmentWorkspace
			}
		}
		c.MCP = c.MCP || c.WriteMemory || c.ReadThreads
		c.IncludeMemory = c.IncludeMemory || c.WriteMemory
		if c.SkipMemory && (c.IncludeGlobal || c.IncludeMemory) {
			return q, machine, errLaunch
		}
		c.Provider, c.Model = q.Provider, q.Model
		q.Provider, q.Model = "", ""
		if c.Key == "" {
			c.Key = newID()
		}
		if fork {
			if n != 2 || c.Scratch || f.Arg(0) == "" {
				return q, machine, errLaunch
			}
			c.Parent = f.Arg(0)
		} else if op == "start" && c.Scratch {
			if n != 1 {
				return q, machine, errLaunch
			}
		} else if op == "start" {
			if n == 2 {
				dir = f.Arg(0)
			}
			if c.Project, err = projects.Resolve(dir); err != nil {
				return
			}
		} else {
			c.Thread = f.Arg(0)
		}
		c.Text, err = content(in, f.Arg(n-1))
	case "rewind":
		if n != 2 {
			return q, machine, errLaunch
		}
		q.Op, q.Thread, q.Key = host.Rewind, f.Arg(0), f.Arg(1)
	case "move":
		if n != 2 || f.Arg(0) == "" || f.Arg(1) == "" {
			return q, machine, errLaunch
		}
		q.Op, q.Thread = host.Move, f.Arg(0)
		q.Project, err = projects.Resolve(f.Arg(1))
	case "list", "search":
		if op == "list" && n != 0 || op == "search" && (n != 1 || f.Arg(0) == "") {
			return q, machine, errLaunch
		}
		q.Op = host.List
		q.Query.Text = f.Arg(0)
		if dir != "" {
			q.Query.Project, err = projects.Resolve(dir)
		}
	case "rename", "retitle", "pin", "unpin", "settle", "snooze", "archive", "restore", "undo-state":
		count := 1
		if op == "rename" || op == "snooze" {
			count = 2
		}
		if n != count {
			return q, machine, errLaunch
		}
		q.Op, q.Thread = host.Organize, f.Arg(0)
		q.Edit.Action, q.Edit.Value = op, f.Arg(1)
	case "steer":
		if n != 3 {
			return q, machine, errLaunch
		}
		q.Op, q.Submit.Thread, q.Key = host.Steer, f.Arg(0), f.Arg(1)
		if q.Submit.Key == "" {
			q.Submit.Key = newID()
		}
		q.Submit.Text, err = content(in, f.Arg(2))
	case "follow":
		if n != 2 || f.Arg(0) == "" || f.Arg(1) == "" {
			return q, machine, errLaunch
		}
		q.Op, q.Thread, q.Key = host.Follow, f.Arg(0), f.Arg(1)
	case "context", "show", "compact", "clear", "configure", "stop", "status":
		if (op == "stop" && n != 2) || (op != "stop" && n != 1) {
			return q, machine, errLaunch
		}
		q.Op = host.Op(op)
		q.Thread = f.Arg(0)
		q.Key = f.Arg(1)

	default:
		return q, machine, errLaunch
	}
	return
}
