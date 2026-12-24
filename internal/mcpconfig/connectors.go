package mcpconfig

import (
	"errors"
	"maps"
	"strings"
)

// Connectors records which connectors of a CLI's own account the user allowed.
// All of them are off by default. A project overrides the choice for all projects.
type Connectors struct {
	User     ConnectorChoices            `json:"user,omitempty"`
	Projects map[string]ConnectorChoices `json:"projects,omitempty"`
}

// ConnectorChoices maps a provider and a connector ID to the choice.
type ConnectorChoices map[string]map[string]ConnectorChoice

type ConnectorChoice struct {
	Name string `json:"name"`
	On   bool   `json:"on"`
}

func (c Connectors) Validate() error {
	for project, choices := range c.Projects {
		if !validProject(project) {
			return errors.New("invalid connector project")
		}
		if err := choices.validate(); err != nil {
			return err
		}
	}
	return c.User.validate()
}

func (c ConnectorChoices) validate() error {
	for provider, choices := range c {
		for id, v := range choices {
			if err := validConnector(provider, id, v.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// A Claude connector is allowed by address, where a wildcard would allow more.
func validConnector(provider, id, name string) error {
	ok := id != "" && clean(id) && clean(name)
	switch provider {
	case "claude":
		ok = ok && strings.HasPrefix(id, "https://") && !strings.Contains(id, "*")
	case "codex":
		ok = ok && id != "_default"
	default:
		ok = false
	}
	if !ok {
		return errors.New("invalid connector")
	}
	return nil
}

// Effective returns the allowed connectors of a provider, by ID.
func (c Connectors) Effective(project, provider string) map[string]ConnectorChoice {
	out := map[string]ConnectorChoice{}
	maps.Copy(out, c.User[provider])
	maps.Copy(out, c.Projects[project][provider])
	maps.DeleteFunc(out, func(_ string, v ConnectorChoice) bool { return !v.On })
	return out
}

// Set allows or blocks a connector for one project, or for all projects. The
// latter also drops the choice of the given project, so that it applies there.
func (c *Connectors) Set(project string, all bool, provider, id string, v ConnectorChoice) error {
	if err := validConnector(provider, id, v.Name); err != nil {
		return err
	}
	if !validProject(project) {
		return errors.New("invalid connector project")
	}
	delete(c.Projects[project][provider], id)
	if all {
		delete(c.User[provider], id)
	}
	if c.User[provider][id].On == v.On {
		return nil
	}
	target := &c.User
	if !all {
		own := c.Projects[project]
		target = &own
	}
	if *target == nil {
		*target = ConnectorChoices{}
	}
	if (*target)[provider] == nil {
		(*target)[provider] = map[string]ConnectorChoice{}
	}
	(*target)[provider][id] = v
	if !all {
		if c.Projects == nil {
			c.Projects = map[string]ConnectorChoices{}
		}
		c.Projects[project] = *target
	}
	return nil
}
