package terminal

import (
	"context"
	"fmt"
	"strings"
)

// MCPServer describes one server that hive offers to every CLI.
type MCPServer struct {
	Name, Scope, Transport, State, Problem string
}

const noMCPServers = "No MCP servers. Add one with /mcp add <name> --url <url> --oauth, or /mcp add <name> -- <command>"

type mcpAction struct{ op, label, desc string }

// status is what the menu shows, with the actions that fit the state.
func (s MCPServer) status() (string, []mcpAction) {
	login := mcpAction{"login", "Sign in", "Open the browser"}
	logout := mcpAction{"logout", "Sign out", "Delete the saved sign-in from this computer"}
	disable := mcpAction{"disable", "Disable", "In this project only"}
	switch s.State {
	case "login_required":
		return "needs sign-in", []mcpAction{login, disable}
	case "authorized":
		login.label = "Sign in again"
		return "signed in", []mcpAction{login, logout, disable}
	case "disabled":
		if s.Scope == "user" {
			return "disabled", []mcpAction{{"enable", "Enable", "In all projects"}}
		}
		return "disabled", []mcpAction{{"enable", "Enable", "In this project only"}}
	case "unavailable":
		return "unavailable: " + field(s.Problem), []mcpAction{disable}
	}
	return "ready", []mcpAction{disable}
}

// handleMCP opens a menu, or runs the same commands as hive mcp.
func (c Client) handleMCP(ctx context.Context, d dialogue, arg string, in lineReader) {
	if c.Manage == nil || c.MCPServers == nil {
		fmt.Fprintln(c.Err, "/mcp is unavailable in this session")
		return
	}
	if args := splitCommandArgs(arg); len(args) > 0 {
		c.manageMCP(ctx, d, args)
		return
	}
	for ctx.Err() == nil {
		servers, err := c.MCPServers(d.dir)
		if err != nil {
			fmt.Fprintln(c.Err, Safe(err.Error()))
			return
		}
		items := make([]pickerItem, 0, len(servers)+len(connectorAgents))
		for _, s := range servers {
			state, _ := s.status()
			label := fmt.Sprintf("%-20s %-8s %s", field(s.Name), field(s.Scope), state)
			items = append(items, pickerItem{key: s.Name, label: label, search: strings.ToLower(label)})
		}
		agents := connectorAgents
		if c.Connectors == nil {
			agents = nil
		}
		for _, a := range agents {
			label := a.title + "  signed in through " + a.account
			items = append(items, pickerItem{key: a.provider, label: label, search: strings.ToLower(label)})
		}
		if len(items) == 0 {
			fmt.Fprintln(c.Out, noMCPServers)
			return
		}
		index, handled, err := c.pickInteractive(ctx, in, "MCP servers", items)
		if !handled {
			c.manageMCP(ctx, d, []string{"list"})
			return
		}
		if err != nil || index < 0 {
			return
		}
		if index >= len(servers) {
			c.chooseConnectors(ctx, d, in, agents[index-len(servers)])
			continue
		}
		s := servers[index]
		state, actions := s.status()
		choices := make([]overlayChoice, len(actions))
		for i, a := range actions {
			choices[i] = overlayChoice{label: a.label, desc: a.desc}
		}
		if i, _ := c.chooseOverlay(ctx, c.Out, in, field(s.Name)+"  "+state, choices); i >= 0 {
			args := []string{actions[i].op, s.Name}
			if s.State == "disabled" {
				args = append(args, "--scope", s.Scope) // where it was turned off
			}
			c.manageMCP(ctx, d, args)
		}
	}
}

func (c Client) manageMCP(ctx context.Context, d dialogue, args []string) {
	if d.dir != "" {
		// After the name, but before the flags and the command of a server.
		at := 1
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			at = 2
		}
		args = append(append(append([]string{}, args[:at]...), "--project", d.dir), args[at:]...)
	}
	if args[0] == "login" {
		fmt.Fprintln(c.Out, "Finish signing in with your browser. Ctrl+C cancels.")
	}
	c.interruptible(ctx, func(ctx context.Context) error { return c.Manage(ctx, "mcp", args, d.id, c.API, c.Out) })
}

// interruptible waits for a slow step. Ctrl+C cancels it and returns to the
// prompt. It reports whether the step succeeded.
func (c Client) interruptible(ctx context.Context, step func(context.Context) error) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	drainInterrupts(c.Interrupts)
	defer drainInterrupts(c.Interrupts)
	done := make(chan error, 1)
	go func() { done <- step(ctx) }()
	var err error
	select {
	case err = <-done:
	case <-c.Interrupts:
		cancel()
		if err = <-done; err != nil {
			fmt.Fprintln(c.Err, "Canceled")
			return false
		}
	}
	if err != nil {
		fmt.Fprintln(c.Err, Safe(err.Error()))
	}
	return err == nil
}
