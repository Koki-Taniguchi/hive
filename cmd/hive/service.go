package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/host"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
	"github.com/Koki-Taniguchi/hive/internal/infra/sysservice"
	"github.com/Koki-Taniguchi/hive/internal/service"
)

var hiveVersion = "0.1.0-dev"

const serviceUsage = `usage: hive service <command> [flags]

Commands:
  install    Install and start the background hive OS service (launchd / systemd)
  status     Show background service installation and runtime state
  restart    Restart the installed background service
  uninstall  Stop and remove the background service
  protect    Configure memory protection bounds (MemoryHigh/MemoryMax & GOMEMLIMIT)
`

func manageService(ctx context.Context, home string, args []string, mgr sysservice.Manager, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, serviceUsage)
		return nil
	}
	if mgr.HomeDir == "" {
		mgr.HomeDir = home
	}

	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("service install", flag.ContinueOnError)
		remoteListen := fs.String("remote-listen", service.DefaultListenAddr, "remote/MCP HTTP listen address (localhost-only by default)")
		webhookListen := fs.String("webhook-listen", "", "optional webhook HTTP listen address")
		memHigh := fs.Int("mem-high-mb", 0, "optional systemd MemoryHigh in MB")
		memMax := fs.Int("mem-max-mb", 0, "optional systemd MemoryMax in MB")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		env, err := serviceEnv()
		if err != nil {
			return err
		}
		cfg := service.Config{
			ExtraEnv:      env,
			Executable:    exe,
			HomeDir:       home,
			RemoteListen:  *remoteListen,
			WebhookListen: *webhookListen,
			MemoryHighMB:  *memHigh,
			MemoryMaxMB:   *memMax,
		}
		unitPath, err := mgr.Install(ctx, cfg)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Installed background service: %s\n", unitPath)
		fmt.Fprintf(out, "Environment file: %s\n", mgr.EnvPath())
		return nil

	case "status":
		if _, err := parseArgs("service status", 0, 0, args[1:], out); err != nil {
			return err
		}
		installed, running, unitPath, detail := mgr.Status(ctx, service.DefaultLaunchdLabel)
		state := "not installed"
		if installed && running {
			state = "running"
		} else if installed {
			state = "stopped"
		}
		fmt.Fprintf(out, "Service: %s\n", state)
		if unitPath != "" {
			fmt.Fprintf(out, "Unit:    %s\n", unitPath)
		}
		if detail != "" {
			fmt.Fprintf(out, "Detail:  %s\n", detail)
		}
		return nil

	case "restart":
		if _, err := parseArgs("service restart", 0, 0, args[1:], out); err != nil {
			return err
		}
		if err := mgr.Restart(ctx, service.DefaultLaunchdLabel); err != nil {
			return err
		}
		fmt.Fprintln(out, "Restarted background service.")
		return nil

	case "uninstall":
		if _, err := parseArgs("service uninstall", 0, 0, args[1:], out); err != nil {
			return err
		}
		if err := mgr.Uninstall(ctx, service.DefaultLaunchdLabel); err != nil {
			return err
		}
		fmt.Fprintln(out, "Uninstalled background service.")
		return nil

	case "protect":
		fs := flag.NewFlagSet("service protect", flag.ContinueOnError)
		memHigh := fs.Int("mem-high-mb", 2048, "soft memory limit in MB")
		memMax := fs.Int("mem-max-mb", 4096, "hard memory limit in MB")
		remoteListen := fs.String("remote-listen", service.DefaultListenAddr, "remote/MCP HTTP listen address")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		env, err := serviceEnv()
		if err != nil {
			return err
		}
		cfg := service.Config{
			ExtraEnv:     env,
			Executable:   exe,
			HomeDir:      home,
			RemoteListen: *remoteListen,
		}
		unitPath, err := mgr.Protect(ctx, cfg, *memHigh, *memMax)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Updated service memory protection (high=%dMB max=%dMB): %s\n", *memHigh, *memMax, unitPath)
		return nil

	default:
		return fmt.Errorf("unknown service command %q\n\n%s", args[0], serviceUsage)
	}
}

// serviceEnv keeps the service on the policy file in use now. The service does
// not inherit this environment.
func serviceEnv() (map[string]string, error) {
	path, err := managedPolicyPath()
	if err != nil {
		return nil, errors.New("cannot resolve managed policy path")
	}
	if path == "" {
		return nil, nil
	}
	return map[string]string{managedinfra.EnvPolicyPath: path}, nil
}

func runDoctor(ctx context.Context, home string, args []string, server host.Executor, mgr sysservice.Manager, out io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON report")
	if err := parseOptions(fs, args, out); err != nil {
		return err
	}
	var info *host.ServerInfo
	if server != nil {
		if v, err := serverCommand(ctx, server, host.ServerStatus); err == nil {
			info = v
		}
	}
	rep := sysservice.CollectDoctor(ctx, home, hiveVersion, info, mgr)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		for _, c := range rep.Checks {
			tag := strings.ToUpper(string(c.Severity))
			fmt.Fprintf(out, "[%-5s] %-14s %s\n", tag, c.Name, c.Summary)
			if c.Hint != "" {
				fmt.Fprintf(out, "        hint: %s\n", c.Hint)
			}
		}
		fmt.Fprintf(out, "Summary: ok=%v warnings=%d errors=%d\n", rep.OK, rep.Warnings, rep.Errors)
	}
	if !rep.OK {
		return errors.New("hive doctor detected configuration or storage errors")
	}
	return nil
}
