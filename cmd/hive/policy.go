package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
	"github.com/Koki-Taniguchi/hive/internal/managed"
)

const policyUsage = `usage: hive policy <command> [args]

Commands:
  check [path]          Validate the active managed policy or a specific JSON file
  show                  Display the active managed policy and its source path
  settings              Show effective settings after managed defaults and locks
  templates [profile]   Print a starter policy JSON (standard | strict | enterprise)
`

func managePolicy(home string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, policyUsage)
		return nil
	}
	switch args[0] {
	case "check":
		if len(args) >= 2 {
			p, err := managedinfra.LoadFile(args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Policy OK: %s (version=%d max_permission=%s)\n", args[1], p.Version, p.MaxPermission)
			return nil
		}
		p, src, active, err := managedinfra.Load(home)
		if err != nil {
			return err
		}
		if !active {
			fmt.Fprintln(out, "No managed policy active.")
			return nil
		}
		fmt.Fprintf(out, "Policy OK: %s (version=%d max_permission=%s)\n", src, p.Version, p.MaxPermission)
		return nil

	case "show":
		p, src, active, err := managedinfra.Load(home)
		if err != nil {
			return err
		}
		if !active {
			fmt.Fprintln(out, "No managed policy active.")
			return nil
		}
		fmt.Fprintf(out, "Source: %s\n", src)
		raw, _ := json.MarshalIndent(p, "", "  ")
		fmt.Fprintln(out, string(raw))
		return nil

	case "settings":
		p, src, active, err := managedinfra.Load(home)
		if err != nil {
			return err
		}
		userCfg, _ := readSettings(home)
		userMap := map[string]string{}
		if prov := userCfg.Defaults.Provider; prov != "" {
			userMap["provider"] = prov
			if pp, ok := userCfg.Defaults.Providers[prov]; ok {
				if pp.Model != "" {
					userMap["model"] = pp.Model
				}
				if pp.Permission != "" {
					userMap["permission_mode"] = string(pp.Permission)
				}
			}
		}
		if !active {
			fmt.Fprintln(out, "Managed policy: inactive")
		} else {
			fmt.Fprintf(out, "Managed policy: %s\n", src)
			userMap = p.EffectiveSettings(userMap)
		}
		if len(userMap) == 0 {
			fmt.Fprintln(out, "Effective defaults: built-in")
			return nil
		}
		for _, k := range slices.Sorted(maps.Keys(userMap)) {
			lockTag := ""
			if active && p.IsLocked(k) {
				lockTag = " (locked)"
			}
			fmt.Fprintf(out, "  %-18s %s%s\n", k, userMap[k], lockTag)
		}
		return nil

	case "templates", "template":
		profile := "standard"
		if len(args) >= 2 && strings.TrimSpace(args[1]) != "" {
			profile = args[1]
		}
		tmpl, err := managed.RenderTemplate(profile)
		if err != nil {
			return err
		}
		fmt.Fprint(out, tmpl)
		return nil

	default:
		return fmt.Errorf("unknown policy command %q\n\n%s", args[0], policyUsage)
	}
}
