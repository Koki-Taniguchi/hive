package terminal

import (
	"fmt"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only project the private file onto labels and startup arguments. The
// service rechecks access and chooses the effective mode on every turn.
func (c Client) settings(warn bool) domain.Settings {
	if c.Settings == nil {
		return domain.Settings{}
	}
	cfg, err := c.Settings()
	if err != nil || cfg.Validate() != nil {
		if warn {
			fmt.Fprintln(c.Err, "Could not load userdata/settings.json; check file format and permissions.")
		}
		return domain.Settings{}
	}
	return cfg
}

// Unreadable settings may hold an opt-out, so they count as configured.
func (c Client) permissionConfigured(project string) bool {
	if c.Settings == nil {
		return false
	}
	cfg, err := c.Settings()
	return err != nil || cfg.Validate() != nil || cfg.ConfiguresPermission(project)
}

// A scratch project is assigned by the host when the first request is
// admitted. A detached reply carries just the thread and request IDs.
func scratchProject(id string, status *usecase.ThreadStatus) (string, bool) {
	if status == nil || status.Thread.ID != id {
		return "", false
	}
	th := status.Thread
	if !th.Workspace.Scratch || th.Project == "" || th.Workspace.Directory != th.Project {
		return "", false
	}
	return th.Project, true
}

func (c Client) settingsStatus(dir, provider string, budget int, scratch bool) {
	if scratch {
		dir = ""
	}
	cfg := c.settings(true)
	v := cfg.Choose(dir, provider)
	if v.Disabled {
		fmt.Fprintf(c.Out, "Provider %s is disabled for this project\n", field(v.Provider))
	}
	origin := "built-in"
	if budget != 0 {
		origin = "flag"
	} else {
		budget = v.HistoryBudget
		if cfg.Projects[dir].HistoryBudget != 0 {
			origin = "project settings"
		} else if budget != 0 {
			origin = "user defaults"
		}
	}
	limit, _ := domain.HistoryBudget(budget)
	fmt.Fprintf(c.Out, "History budget  %d bytes (%s)\n", limit, origin)
	user, project := cfg.Instructions(dir)
	if user != "" {
		fmt.Fprintln(c.Out, "Instructions    user defaults")
	}
	if project != "" {
		fmt.Fprintln(c.Out, "Instructions    project settings")
	}
}
