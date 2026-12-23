package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/provider"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

type installedCLI struct {
	Name         string              `json:"name"`
	Installed    bool                `json:"installed"`
	Path         string              `json:"path,omitempty"`
	Capabilities agent.Capabilities  `json:"capabilities"`
	Permissions  []policy.Permission `json:"permissions"`
}

// Only check PATH. A list request must not start a CLI or open a profile.
func providers(args []string, w io.Writer) error {
	if len(args) > 1 || len(args) == 1 && args[0] != "--json" && args[0] != "--verbose" {
		return errors.New("hive providers [--verbose | --json] / hive providers --models [--provider NAME] [--refresh] [--json]")
	}
	var rows []installedCLI
	for _, name := range []string{"codex", "claude", "agy", "pi"} {
		item := installedCLI{Name: name, Capabilities: provider.Capabilities(name), Permissions: policy.Permissions(name)}
		if path, err := exec.LookPath(name); err == nil {
			item.Path = path
			item.Installed = true
		}
		rows = append(rows, item)
	}
	if len(args) == 1 && args[0] == "--json" {
		return json.NewEncoder(w).Encode(rows)
	}
	for _, item := range rows {
		path := item.Path
		if path == "" {
			path = "not found"
		}
		fmt.Fprintf(w, "%-8s %s\n", item.Name, terminal.Safe(path))
		if len(args) == 1 {
			c := item.Capabilities
			choices := []string{"temporary"}
			if c.Plan {
				choices = append(choices, "/plan")
			}
			if c.Steer {
				choices = append(choices, "/steer")
			}
			if c.Questions {
				choices = append(choices, "questions")
			}
			if c.Models {
				choices = append(choices, "/model --refresh")
			}
			if c.Limits {
				choices = append(choices, "/usage --refresh")
			}
			fmt.Fprintf(w, "         features     %s\n         permissions  %v\n", strings.Join(choices, ", "), item.Permissions)
		}
	}
	return nil
}
