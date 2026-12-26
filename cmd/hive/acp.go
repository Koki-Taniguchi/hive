package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/acpclient"
	"github.com/Koki-Taniguchi/hive/internal/infra/acpstore"
)

const acpUsage = `usage: hive providers acp <command> [flags]

Commands:
  registry   List agents available in the built-in ACP Registry
  list       List configured generic ACP agents
  add        Add an agent from the ACP Registry (--from-registry ID) or a custom command
  remove     Remove a configured ACP agent
`

func manageACPProviders(ctx context.Context, home string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, acpUsage)
		return nil
	}
	store := acpstore.NewStore(home)

	switch args[0] {
	case "registry":
		if _, err := parseArgs("providers acp registry", 0, 0, args[1:], out); err != nil {
			return err
		}
		for _, a := range acpclient.BuiltinRegistry() {
			status := "not installed"
			if p, err := exec.LookPath(a.Command); err == nil {
				status = p
			}
			fmt.Fprintf(out, "%-14s  %-14s  cmd=%-12s  args=%-10s  %s\n",
				a.ID, a.Name, a.Command, strings.Join(a.Args, " "), status)
		}
		return nil

	case "list", "ls":
		if _, err := parseArgs("providers acp list", 0, 0, args[1:], out); err != nil {
			return err
		}
		agents, err := store.List()
		if err != nil {
			return err
		}
		if len(agents) == 0 {
			fmt.Fprintln(out, "No generic ACP agents configured. See 'hive providers acp registry'.")
			return nil
		}
		for _, a := range agents {
			fmt.Fprintf(out, "%-14s  %-10s  %-16s  %s %s\n",
				a.ID, a.Source, a.Name, a.Command, strings.Join(a.Args, " "))
		}
		return nil

	case "add":
		fs := flag.NewFlagSet("providers acp add", flag.ContinueOnError)
		fromReg := fs.String("from-registry", "", "add a built-in ACP Registry agent by ID")
		id := fs.String("id", "", "custom agent ID")
		name := fs.String("name", "", "display name")
		command := fs.String("command", "", "executable path or name (no shell expansion)")
		version := fs.String("version", "", "optional version tag")
		sha := fs.String("sha256", "", "optional expected SHA-256 hex digest")
		var argFlags stringList
		fs.Var(&argFlags, "arg", "argument passed directly without shell expansion (repeatable)")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		if strings.TrimSpace(*fromReg) != "" {
			saved, err := store.AddFromRegistry(ctx, strings.TrimSpace(*fromReg), *command, *version)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Added ACP registry agent %s (%s: %s %s)\n", saved.ID, saved.Name, saved.Command, strings.Join(saved.Args, " "))
			return nil
		}
		saved, err := store.Save(ctx, acpclient.AgentSpec{
			ID:      *id,
			Name:    *name,
			Command: *command,
			Args:    []string(argFlags),
			Version: *version,
			SHA256:  *sha,
			Source:  acpclient.SourceCustom,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Added custom ACP agent %s (%s: %s %s)\n", saved.ID, saved.Name, saved.Command, strings.Join(saved.Args, " "))
		return nil

	case "remove", "rm", "delete":
		id, err := parseID("providers acp remove <id>", args[1:], out)
		if err != nil {
			return err
		}
		ok, err := store.Remove(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("ACP agent %q not found", id)
		}
		fmt.Fprintf(out, "Removed ACP agent %s\n", id)
		return nil

	default:
		return fmt.Errorf("unknown providers acp command %q\n\n%s", args[0], acpUsage)
	}
}
