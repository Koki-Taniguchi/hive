package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/infra/skillsfs"
	"github.com/Koki-Taniguchi/hive/internal/skills"
)

const skillsHelp = `Usage: hive skills <list|show|check|agents> [options]

Discover and inspect Agent Skills (SKILL.md) and AGENTS.md instruction files
shared across Claude Code, Codex, Antigravity, Pi, and ACP agents.

Subcommands:
  list [--project DIR] [--json]       List discovered project and user skills
  show <name> [--project DIR]         Display a skill's metadata and SKILL.md body
  check [--project DIR] [--json]      Validate SKILL.md and AGENTS.md files
  agents [--project DIR] [--json]     Show active AGENTS.md files for this folder

Invoke a skill inside any prompt with $skill-name or /skill <name> [prompt].
`

func manageSkills(args []string, out io.Writer) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	if args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		_, err := io.WriteString(out, skillsHelp)
		return err
	}
	op := args[0]
	tail := args[1:]
	if strings.HasPrefix(op, "-") {
		op = "list"
		tail = args
	}

	fs := flag.NewFlagSet("skills "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var project string
	var asJSON bool
	fs.StringVar(&project, "project", "", "project directory")
	fs.BoolVar(&asJSON, "json", false, "JSON output")
	if err := fs.Parse(tail); err != nil {
		return fmt.Errorf("%w (run hive skills --help)", err)
	}
	resolved, err := (localProjects{}).Resolve(project)
	if err != nil {
		return err
	}

	switch op {
	case "list":
		found, issues := skillsfs.DiscoverSkills(resolved, os.Getenv)
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{"project": resolved, "skills": found, "issues": issues})
		}
		if len(found) == 0 {
			fmt.Fprintf(out, "No Agent Skills found for %s\n", resolved)
			fmt.Fprintln(out, "Add skills under .agents/skills/<name>/SKILL.md or ~/.agents/skills/<name>/SKILL.md")
		} else {
			fmt.Fprintf(out, "Agent Skills for %s (%d found)\n", resolved, len(found))
			for _, sk := range found {
				desc := sk.Description
				if runes := []rune(desc); len(runes) > 90 {
					desc = string(runes[:89]) + "…"
				}
				fmt.Fprintf(out, "  $%-20s [%-7s %-17s]  %s\n", sk.Name, sk.Scope, sk.Source, desc)
			}
		}
		if len(issues) > 0 {
			fmt.Fprintf(out, "Warning: %d invalid SKILL.md file(s) skipped (run `hive skills check` for details)\n", len(issues))
		}
		return nil

	case "show":
		if fs.NArg() != 1 {
			return errors.New("usage: hive skills show <name> [--project DIR]")
		}
		name := strings.TrimPrefix(strings.TrimSpace(fs.Arg(0)), "$")
		found, _ := skillsfs.DiscoverSkills(resolved, os.Getenv)
		for _, sk := range found {
			if sk.Name == name {
				if asJSON {
					enc := json.NewEncoder(out)
					enc.SetIndent("", "  ")
					return enc.Encode(sk)
				}
				fmt.Fprintf(out, "Name:        %s\nScope:       %s (%s)\nPath:        %s\nDescription: %s\n", sk.Name, sk.Scope, sk.Source, sk.Path, sk.Description)
				if sk.License != "" {
					fmt.Fprintf(out, "License:     %s\n", sk.License)
				}
				if sk.Compatibility != "" {
					fmt.Fprintf(out, "Compat:      %s\n", sk.Compatibility)
				}
				if sk.Body != "" {
					fmt.Fprintf(out, "\n%s\n", sk.Body)
				}
				return nil
			}
		}
		return fmt.Errorf("skill %q not found (run `hive skills list`)", name)

	case "check":
		found, issues := skillsfs.DiscoverSkills(resolved, os.Getenv)
		docs := skillsfs.DiscoverInstructions(resolved, os.Getenv)
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			if err := enc.Encode(map[string]any{"project": resolved, "skills": len(found), "agents_docs": len(docs), "issues": issues}); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(out, "Checked %s: %d valid skill(s), %d AGENTS.md file(s), %d issue(s)\n", resolved, len(found), len(docs), len(issues))
			for _, iss := range issues {
				fmt.Fprintf(out, "  [ERROR] %s: %s\n", iss.Path, iss.Message)
			}
		}
		if len(issues) > 0 {
			return fmt.Errorf("%d invalid skill definition(s)", len(issues))
		}
		return nil

	case "agents":
		docs := skillsfs.DiscoverInstructions(resolved, os.Getenv)
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{"project": resolved, "docs": docs})
		}
		if len(docs) == 0 {
			fmt.Fprintf(out, "No AGENTS.md files found for %s\n", resolved)
			return nil
		}
		fmt.Fprintf(out, "Active AGENTS.md instructions for %s (%d file(s))\n", resolved, len(docs))
		for _, d := range docs {
			fmt.Fprintf(out, "  [%-7s %-18s] %s (%d bytes)\n", d.Scope, d.Kind, d.Path, len(d.Content))
		}
		merged := skills.MergeInstructions(docs, skills.DefaultAgentsBudget)
		fmt.Fprintf(out, "Combined prompt budget used: %d / %d bytes\n", len(merged), skills.DefaultAgentsBudget)
		return nil

	default:
		return fmt.Errorf("unknown skills subcommand %q (run hive skills --help)", op)
	}
}
