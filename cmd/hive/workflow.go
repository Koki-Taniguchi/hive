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
		fs.SetOutput(io.Discard)
		filePath := fs.String("file", "", "path to workflow JSON definition")
		if err := fs.Parse(args[1:]); err != nil {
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
		if len(args) < 2 {
			return errors.New("usage: hive workflow show <id>")
		}
		d, ok, err := store.GetDefinition(args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workflow %q not found", args[1])
		}
		raw, _ := json.MarshalIndent(d, "", "  ")
		fmt.Fprintln(out, string(raw))
		return nil

	case "delete", "rm":
		if len(args) < 2 {
			return errors.New("usage: hive workflow delete <id>")
		}
		ok, err := store.DeleteDefinition(ctx, args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workflow %q not found", args[1])
		}
		fmt.Fprintf(out, "Deleted workflow %s\n", args[1])
		return nil

	case "run":
		if len(args) < 2 {
			return errors.New("usage: hive workflow run <workflow-id> [--target NAME] [--state JSON]")
		}
		wfID := args[1]
		fs := flag.NewFlagSet("workflow run", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		target := fs.String("target", "", "optional run target label")
		stateJSON := fs.String("state", "", "optional initial shared state JSON object")
		if err := fs.Parse(args[2:]); err != nil {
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
		wfID := ""
		if len(args) >= 2 {
			wfID = args[1]
		}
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
		if len(args) < 2 {
			return errors.New("usage: hive workflow status <run-id>")
		}
		r, ok, err := store.GetRun(args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("workflow run %q not found", args[1])
		}
		raw, _ := json.MarshalIndent(r, "", "  ")
		fmt.Fprintln(out, string(raw))
		return nil

	case "approve":
		if len(args) < 2 {
			return errors.New("usage: hive workflow approve <run-id> [--reject] [--answer TEXT]")
		}
		runID := args[1]
		fs := flag.NewFlagSet("workflow approve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		reject := fs.Bool("reject", false, "reject approval step")
		answer := fs.String("answer", "", "optional response stored in workflow state")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		run, err := runner.Approve(ctx, runID, !*reject, *answer)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Run %s  status=%s  step=%d\n", run.ID, run.Status, run.CurrentStep)
		return nil

	case "pause":
		if len(args) < 2 {
			return errors.New("usage: hive workflow pause <run-id>")
		}
		run, err := runner.Pause(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Paused run %s\n", run.ID)
		return nil

	case "resume":
		if len(args) < 2 {
			return errors.New("usage: hive workflow resume <run-id>")
		}
		run, err := runner.Resume(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Resumed run %s  status=%s\n", run.ID, run.Status)
		return nil

	case "cancel":
		if len(args) < 2 {
			return errors.New("usage: hive workflow cancel <run-id>")
		}
		run, err := runner.Cancel(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Cancelled run %s\n", run.ID)
		return nil

	default:
		return fmt.Errorf("unknown workflow command %q\n\n%s", args[0], workflowUsage)
	}
}
