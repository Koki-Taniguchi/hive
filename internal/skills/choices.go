package skills

import "errors"

// Choices records the skills that the user turned on or off. A skill without a
// choice is on, and the choice of a project overrides the one for all projects.
type Choices struct {
	User     map[string]bool            `json:"user,omitempty"`
	Projects map[string]map[string]bool `json:"projects,omitempty"`
}

func (c Choices) Enabled(project, name string) bool {
	if on, ok := c.Projects[project][name]; ok {
		return on
	}
	on, ok := c.User[name]
	return on || !ok
}

// Set changes one project, or all projects when project is empty.
func (c *Choices) Set(project, name string, on bool) error {
	if !ValidName(name) {
		return errors.New("invalid skill name")
	}
	target := &c.User
	if project != "" {
		own := c.Projects[project]
		target = &own
	}
	if *target == nil {
		*target = map[string]bool{}
	}
	(*target)[name] = on
	if project != "" {
		if c.Projects == nil {
			c.Projects = map[string]map[string]bool{}
		}
		c.Projects[project] = *target
	}
	return nil
}

// Filter keeps the skills that are on for the project.
func (c Choices) Filter(project string, all []Skill) []Skill {
	var on []Skill
	for _, s := range all {
		if c.Enabled(project, s.Name) {
			on = append(on, s)
		}
	}
	return on
}
