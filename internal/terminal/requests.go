package terminal

import (
	"io"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func parseMemory(projects Projects, in io.Reader, op string, args []string) (q host.Request, machine bool, err error) {
	f := commandFlags(op, &machine)
	var dir string
	var global bool
	f.BoolVar(&global, "global", false, "")
	f.StringVar(&dir, "project", "", "")
	if op == "set" || op == "remove" || op == "undo" {
		f.Func("if-revision", "", func(raw string) error {
			v, err := strconv.ParseUint(raw, 10, 64)
			if err == nil {
				q.Expected = &v
			}
			return err
		})
	}
	if err = f.Parse(args); err != nil {
		return
	}
	count, known := map[string]int{"list": 0, "show": 1, "search": 1, "set": 2, "remove": 1, "undo": 0, "auto": 1}[op]
	if !known || f.NArg() != count || count > 0 && strings.TrimSpace(f.Arg(0)) == "" || global && dir != "" {
		return q, machine, errLaunch
	}
	q.Project = domain.GlobalMemory
	if !global {
		q.Project, err = projects.Resolve(dir)
		if err != nil {
			return
		}
	}
	q.Op = host.Notes
	switch op {
	case "auto":
		if global || f.Arg(0) != "on" && f.Arg(0) != "off" {
			return q, machine, errLaunch
		}
		q.Op, q.Enable = host.AutoMemory, f.Arg(0) == "on"
	case "show":
		q.Name = f.Arg(0)
	case "search":
		q.Match = f.Arg(0)
	case "undo", "set", "remove":
		q.Op, q.Name, q.Undo = host.EditNote, f.Arg(0), op == "undo"
		if op == "set" {
			var body string
			body, err = content(in, f.Arg(1))
			q.Value = &body
		}
	}
	return
}

func parseQueue(in io.Reader, op string, args []string) (q host.Request, machine bool, err error) {
	f := commandFlags(op, &machine)
	if err = f.Parse(args); err != nil {
		return
	}
	n, known := map[string]int{"list": 1, "pause": 1, "resume": 1, "now": 2, "cancel": 2, "edit": 3}[op]
	if !known || f.NArg() != n {
		return q, machine, errLaunch
	}
	q.Thread = f.Arg(0)
	q.Op = host.Queue
	if op != "list" {
		q.Op = host.ChangeQueue
		q.Change.Action, q.Change.Key = op, f.Arg(1)
		if op == "edit" {
			q.Change.Text, err = content(in, f.Arg(2))
		}
	}
	return
}

// An interactive request is pinned to the open conversation. The command
// line instead takes a thread ID before the optional turn ID.
func parseInspection(op string, args []string, selected string) (q host.Request, machine bool, err error) {
	f := commandFlags(op, &machine)
	v := &q.Inspection
	f.StringVar(&v.Search, "search", "", "")
	switch op {
	case "diff":
		f.StringVar(&v.Source, "source", "", "")
		f.StringVar(&v.Revision, "revision", "", "")
		f.BoolVar(&v.IgnoreSpace, "ignore-space", false, "")
		fallthrough
	case "status":
		f.StringVar(&v.Path, "path", "", "")
	case "commits", "branches", "worktrees":
	default:
		return q, machine, errLaunch
	}
	if err = f.Parse(args); err != nil {
		return
	}
	rest := f.Args()
	if selected == "" {
		if len(rest) == 0 {
			return host.Request{}, machine, errLaunch
		}
		selected, rest = rest[0], rest[1:]
	} else if machine {
		return host.Request{}, false, errLaunch
	}
	if !domain.ValidKey(selected) || len(rest) > 1 {
		return host.Request{}, machine, errLaunch
	}
	if len(rest) == 1 {
		q.Key = rest[0]
		if op != "diff" || !domain.ValidKey(q.Key) {
			return host.Request{}, machine, errLaunch
		}
		if v.Source == "" {
			v.Source = "turn"
		}
	}
	switch v.Source {
	case "", "working", "turn":
		if v.Revision != "" {
			return host.Request{}, machine, errLaunch
		}
	case "base":
	case "commit":
		if v.Revision == "" {
			return host.Request{}, machine, errLaunch
		}
	default:
		return host.Request{}, machine, errLaunch
	}
	if (q.Key != "") != (v.Source == "turn") {
		return host.Request{}, machine, errLaunch
	}
	q.Op, q.Thread, v.Action = host.Inspect, selected, op
	return
}
