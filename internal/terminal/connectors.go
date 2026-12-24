package terminal

import (
	"context"
	"fmt"
	"strings"
)

// Connector is a service that the user connected to the account of one CLI.
type Connector struct {
	ID, Name        string
	NeedsAuth       bool
	User, Effective bool // allowed for all projects, and in this project
}

// ConnectorStore lists the connectors of a CLI and records which ones it may use.
type ConnectorStore interface {
	List(ctx context.Context, project, provider string) ([]Connector, error)
	Allow(ctx context.Context, project string, all bool, provider string, c Connector, on bool) error
}

type connectorAgent struct{ provider, title, account, site string }

var connectorAgents = []connectorAgent{
	{"claude", "Claude connectors", "claude.ai", "https://claude.ai/customize/connectors"},
	{"codex", "Codex apps", "ChatGPT", "https://chatgpt.com"},
}

type connectorAction struct {
	label, desc string
	all, on     bool
}

func (c Connector) status() (string, []connectorAction) {
	project := connectorAction{"Allow in this project", "", false, true}
	if c.Effective {
		off := connectorAction{"Turn off in this project", "", false, false}
		if c.User {
			return "on", []connectorAction{off, {"Turn off in all projects", "", true, false}}
		}
		return "on (this project)", []connectorAction{off, {"Allow in all projects", "", true, true}}
	}
	if c.User {
		return "off (this project)", []connectorAction{project, {"Turn off in all projects", "", true, false}}
	}
	if c.NeedsAuth {
		return "needs sign-in", nil
	}
	return "off", []connectorAction{project, {"Allow in all projects", "", true, true}}
}

func (c Client) chooseConnectors(ctx context.Context, d dialogue, in lineReader, a connectorAgent) {
	fmt.Fprintf(c.Out, "Loading %s…\n", a.title)
	var list []Connector
	if !c.interruptible(ctx, func(ctx context.Context) (err error) {
		list, err = c.Connectors.List(ctx, d.dir, a.provider)
		return err
	}) {
		return
	}
	if len(list) == 0 {
		fmt.Fprintf(c.Out, "No connectors found. Add them at %s\n", a.site)
		return
	}
	for ctx.Err() == nil {
		items := make([]pickerItem, len(list))
		for i, v := range list {
			state, _ := v.status()
			label := fmt.Sprintf("%-28s %s", field(v.Name), state)
			items[i] = pickerItem{key: v.ID, label: label, search: strings.ToLower(label)}
		}
		index, _, err := c.pickInteractive(ctx, in, a.title+" (only "+a.provider+" can use them)", items)
		if err != nil || index < 0 {
			return
		}
		v := list[index]
		state, actions := v.status()
		if len(actions) == 0 {
			fmt.Fprintf(c.Out, "Sign in to %s at %s first\n", field(v.Name), a.site)
			return
		}
		choices := make([]overlayChoice, len(actions))
		for i, action := range actions {
			choices[i] = overlayChoice{label: action.label, desc: action.desc}
		}
		if i, _ := c.chooseOverlay(ctx, c.Out, in, field(v.Name)+"  "+state, choices); i >= 0 {
			all, on := actions[i].all, actions[i].on
			if err := c.Connectors.Allow(ctx, d.dir, all, a.provider, v, on); err != nil {
				fmt.Fprintln(c.Err, Safe(err.Error()))
				return
			}
			list[index].Effective = on
			if all {
				list[index].User = on
			}
		}
	}
}
