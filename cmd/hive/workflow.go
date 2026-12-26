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
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/infra/workflows"
	"github.com/Koki-Taniguchi/hive/internal/workflow"
)

const workflowUsage = `usage: hive workflow <command> [flags]

Commands:
  list      List saved workflow definitions
  add       Save a workflow definition from a JSON file (--file path.json)
  show      Show a workflow definition
  delete    Delete a workflow definition
  run       Start a workflow run
  runs      List workflow runs
  status    Show detailed status and shared state of a workflow run
  approve   Approve or reject a run waiting for human approval
  pause     Pause a running workflow
  resume    Resume a paused workflow
  cancel    Cancel an active workflow run
`

func manageWorkflows(ctx context.Context, home string, args []string, exec host.Executor, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, workflowUsage)
		return nil
	}
	store := workflows.NewStore(home)
	now := time.Now().UTC()
	var disp automation.Dispatcher
	if exec != nil {
		disp = automation.HostDispatcher{Host: exec}
	}
	runner := workflows.Runner{Store: store, Dispatch: disp}

	switch args[0] {
	case "list", "ls":
		if _, err := parseArgs("workflow list", 0, 0, args[1:], out); err != nil {
			return err
		}
		defs, err := store.ListDefinitions()
		if err != nil {
			return err
		}
		if len(defs) == 0 {
			fmt.Fprintln(out, "No workflows configured.")
			return nil
		}
		for _, d := range defs {
			fmt.Fprintf(out, "%-18s  steps=%-2d  max=%-2d  %s\n", d.ID, len(d.Steps), max(d.MaxConcurrency, 1), d.Name)
		}
		return nil

	case "add":
		fs := flag.NewFlagSet("workflow add", flag.ContinueOnError)
		filePath := fs.String("file", "", "path to workflow JSON definition")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		if strings.TrimSpace(*filePath) == "" {
			return errors.New("usage: hive workflow add --file <workflow.json>")
		}
		raw, err := os.ReadFile(*filePath)
		if err != nil {
			return err
		}
		var def workflow.Definition
		if err := json.Unmarshal(raw, &def); err != nil {
			return fmt.Errorf("invalid workflow JSON: %w", err)
		}
		if strings.TrimSpace(def.Project) == "" {
			def.Project = resolveProjectDir("")
		}
		saved, err := store.SaveDefinition(ctx, def, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Saved workflow %s (%s, %d steps)\n", saved.ID, saved.Name, len(saved.Steps))
		return nil

	case "show":
		id, err := parseID("workflow show <id>", args[1:], out)
		if err != nil {
			return err
		}
		d, ok, err := store.GetDefinition(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workflow %q not found", id)
		}
		raw, _ := json.MarshalIndent(d, "", "  ")
		fmt.Fprintln(out, string(raw))
		return nil

	case "delete", "rm":
		id, err := parseID("workflow delete <id>", args[1:], out)
		if err != nil {
			return err
		}
		ok, err := store.DeleteDefinition(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workflow %q not found", id)
		}
		fmt.Fprintf(out, "Deleted workflow %s\n", id)
		return nil

	case "run":
		if len(args) < 2 {
			return errors.New("usage: hive workflow run <workflow-id> [--target NAME] [--state JSON]")
		}
		wfID := args[1]
		fs := flag.NewFlagSet("workflow run <workflow-id>", flag.ContinueOnError)
		target := fs.String("target", "", "optional run target label")
		stateJSON := fs.String("state", "", "optional initial shared state JSON object")
		if err := parseOptions(fs, afterID(args[1:]), out); err != nil {
			return err
		}
		var initState map[string]any
		if strings.TrimSpace(*stateJSON) != "" {
			if err := json.Unmarshal([]byte(*stateJSON), &initState); err != nil {
				return fmt.Errorf("invalid --state JSON: %w", err)
			}
		}
		run, err := runner.Start(ctx, wfID, *target, initState)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Run %s  status=%s  step=%d\n", run.ID, run.Status, run.CurrentStep)
		if run.LastError != "" {
			fmt.Fprintf(out, "Error: %s\n", run.LastError)
		}
		return nil

	case "runs":
		ids, err := parseArgs("workflow runs [workflow-id]", 0, 1, args[1:], out)
		if err != nil {
			return err
		}
		wfID := strings.Join(ids, "")
		runs, err := store.ListRuns(wfID)
		if err != nil {
			return err
		}
		if len(runs) == 0 {
			fmt.Fprintln(out, "No workflow runs.")
			return nil
		}
		for _, r := range runs {
			fmt.Fprintf(out, "%-20s  %-16s  wf=%-16s  step=%d  %s\n", r.ID, r.Status, r.WorkflowID, r.CurrentStep, r.UpdatedAt.UTC().Format(time.RFC3339))
		}
		return nil

	case "status":
		id, err := parseID("workflow status <run-id>", args[1:], out)
		if err != nil {
			return err
		}
		r, ok, err := store.GetRun(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workflow run %q not found", id)
		}
		raw, _ := json.MarshalIndent(r, "", "  ")
		fmt.Fprintln(out, string(raw))
		return nil

	case "approve":
		if len(args) < 2 {
			return errors.New("usage: hive workflow approve <run-id> [--reject] [--answer TEXT]")
		}
		runID := args[1]
		fs := flag.NewFlagSet("workflow approve <run-id>", flag.ContinueOnError)
		reject := fs.Bool("reject", false, "reject approval step")
		answer := fs.String("answer", "", "optional response stored in workflow state")
		if err := parseOptions(fs, afterID(args[1:]), out); err != nil {
			return err
		}
		run, err := runner.Approve(ctx, runID, !*reject, *answer)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Run %s  status=%s  step=%d\n", run.ID, run.Status, run.CurrentStep)
		return nil

	case "pause":
		id, err := parseID("workflow pause <run-id>", args[1:], out)
		if err != nil {
			return err
		}
		run, err := runner.Pause(ctx, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Paused run %s\n", run.ID)
		return nil

	case "resume":
		id, err := parseID("workflow resume <run-id>", args[1:], out)
		if err != nil {
			return err
		}
		run, err := runner.Resume(ctx, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Resumed run %s  status=%s\n", run.ID, run.Status)
		return nil

	case "cancel":
		id, err := parseID("workflow cancel <run-id>", args[1:], out)
		if err != nil {
			return err
		}
		run, err := runner.Cancel(ctx, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Cancelled run %s\n", run.ID)
		return nil

	default:
		return fmt.Errorf("unknown workflow command %q\n\n%s", args[0], workflowUsage)
	}
}
