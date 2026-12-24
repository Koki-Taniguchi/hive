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
		if len(servers) == 0 {
			fmt.Fprintln(c.Out, "No MCP servers. Add one with /mcp add <name> --url <url> --oauth, or /mcp add <name> -- <command>")
			return
		}
		items := make([]pickerItem, len(servers))
		for i, s := range servers {
			state, _ := s.status()
			label := fmt.Sprintf("%-20s %-8s %s", field(s.Name), field(s.Scope), state)
			items[i] = pickerItem{key: s.Name, label: label, search: label}
		}
		index, handled, err := c.pickInteractive(ctx, in, "MCP servers", items)
		if !handled {
			c.manageMCP(ctx, d, []string{"list"})
			return
		}
		if err != nil || index < 0 {
			return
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
	// Signing in waits for the browser. Ctrl+C returns to the prompt.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if args[0] == "login" {
		fmt.Fprintln(c.Out, "Finish signing in with your browser. Ctrl+C cancels.")
	}
	drainInterrupts(c.Interrupts)
	defer drainInterrupts(c.Interrupts)
	done := make(chan error, 1)
	go func() { done <- c.Manage(ctx, "mcp", args, d.id, c.API, c.Out) }()
	var err error
	select {
	case err = <-done:
	case <-c.Interrupts:
		cancel()
		if err = <-done; err != nil {
			fmt.Fprintln(c.Err, "Canceled")
			return
		}
	}
	if err != nil {
		fmt.Fprintln(c.Err, Safe(err.Error()))
	}
}
