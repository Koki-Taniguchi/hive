package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/schedule"
)

const scheduleUsage = `usage: hive schedule <command> [flags]

Commands:
  list    List scheduled tasks
  add     Create a scheduled task (cron, interval, or one-shot)
  show    Show details for a scheduled task
  edit    Update an existing scheduled task
  pause   Pause a scheduled task
  resume  Resume a paused scheduled task
  run     Run a scheduled task immediately
  delete  Delete a scheduled task
`

func manageSchedules(ctx context.Context, home string, args []string, exec host.Executor, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, scheduleUsage)
		return nil
	}
	store := automation.NewScheduleStore(home)
	now := time.Now() // cron fields mean local time

	switch args[0] {
	case "list", "ls":
		fs := flag.NewFlagSet("schedule list", flag.ContinueOnError)
		project := fs.String("project", "", "filter by project directory")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		tasks, err := store.List()
		if err != nil {
			return err
		}
		filterProj := ""
		if strings.TrimSpace(*project) != "" {
			filterProj, _ = filepath.Abs(*project)
		}
		count := 0
		for _, t := range tasks {
			if filterProj != "" && t.Project != filterProj {
				continue
			}
			count++
			state := "active"
			if t.Paused {
				state = "paused"
			}
			spec := scheduleSpec(t)
			nextStr := "-"
			if !t.NextRun.IsZero() && !t.Paused {
				nextStr = t.NextRun.Local().Format(time.RFC3339)
			}
			fmt.Fprintf(out, "%-18s  %-7s  %-16s  %-14s  next=%-20s  %s\n", t.ID, state, spec, t.Target, nextStr, t.Name)
		}
		if count == 0 {
			fmt.Fprintln(out, "No scheduled tasks.")
		}
		return nil

	case "add":
		fs := flag.NewFlagSet("schedule add", flag.ContinueOnError)
		name := fs.String("name", "", "task name")
		prompt := fs.String("prompt", "", "prompt to send")
		project := fs.String("project", "", "project directory (default: current directory)")
		cronExpr := fs.String("cron", "", "5-field cron expression or @hourly/@daily/@weekly")
		intervalStr := fs.String("interval", "", "repeat interval duration (e.g. 5m, 1h)")
		runAtStr := fs.String("at", "", "one-shot RFC3339 timestamp")
		target := fs.String("target", string(schedule.TargetNewThread), "new_thread | reuse_thread | fresh_session")
		threadID := fs.String("thread", "", "target thread ID for reuse_thread/fresh_session")
		delivery := fs.String("delivery", string(schedule.DeliveryQueue), "queue | steer_or_start")
		providerName := fs.String("provider", "", "provider override")
		modelName := fs.String("model", "", "model override")
		effort := fs.String("effort", "", "reasoning effort override")
		mode := fs.String("mode", "", "permission mode ("+modeNames+")")
		silent := fs.Bool("silent", true, "settle silently when reply is empty")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		if err := checkMode(*mode); err != nil {
			return err
		}
		proj := strings.TrimSpace(*project)
		if proj == "" {
			wd, err := os.Getwd()
			if err != nil {
				return err
			}
			proj = wd
		} else if abs, err := filepath.Abs(proj); err == nil {
			proj = abs
		}
		task := schedule.Task{
			Name:         *name,
			Project:      proj,
			Prompt:       *prompt,
			Provider:     *providerName,
			Model:        *modelName,
			Effort:       *effort,
			Mode:         *mode,
			Target:       schedule.TargetKind(*target),
			ThreadID:     *threadID,
			Delivery:     schedule.DeliveryMode(*delivery),
			SilentSettle: *silent,
		}
		specs := 0
		if strings.TrimSpace(*cronExpr) != "" {
			specs++
			task.Kind = schedule.KindCron
			task.Cron = strings.TrimSpace(*cronExpr)
		}
		if strings.TrimSpace(*intervalStr) != "" {
			specs++
			d, err := time.ParseDuration(strings.TrimSpace(*intervalStr))
			if err != nil {
				return fmt.Errorf("invalid --interval: %w", err)
			}
			task.Kind = schedule.KindInterval
			task.IntervalSeconds = int64(d / time.Second)
		}
		if strings.TrimSpace(*runAtStr) != "" {
			specs++
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(*runAtStr))
			if err != nil {
				return fmt.Errorf("invalid --at timestamp (use RFC3339): %w", err)
			}
			task.Kind = schedule.KindOnce
			task.RunAt = ts.UTC()
		}
		if specs != 1 {
			return errors.New("specify exactly one of --cron, --interval, or --at")
		}
		created, err := store.Create(ctx, task, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Created schedule %s (%s)  next=%s\n", created.ID, created.Name, created.NextRun.Local().Format(time.RFC3339))
		return nil

	case "show":
		id, err := parseID("schedule show <id>", args[1:], out)
		if err != nil {
			return err
		}
		t, ok, err := store.Get(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("schedule %q not found", id)
		}
		fmt.Fprintf(out, "ID:       %s\n", t.ID)
		fmt.Fprintf(out, "Name:     %s\n", t.Name)
		fmt.Fprintf(out, "Project:  %s\n", t.Project)
		fmt.Fprintf(out, "Schedule: %s (%s)\n", t.Kind, scheduleSpec(t))
		fmt.Fprintf(out, "Target:   %s", t.Target)
		if t.ThreadID != "" {
			fmt.Fprintf(out, " (thread %s)", t.ThreadID)
		}
		fmt.Fprintln(out)
		fmt.Fprintf(out, "Delivery: %s  silent_settle=%v  paused=%v\n", t.Delivery, t.SilentSettle, t.Paused)
		if t.Provider != "" || t.Model != "" || t.Effort != "" || t.Mode != "" {
			fmt.Fprintf(out, "Agent:    provider=%s model=%s effort=%s mode=%s\n", t.Provider, t.Model, t.Effort, t.Mode)
		}
		if !t.NextRun.IsZero() {
			fmt.Fprintf(out, "Next run: %s\n", t.NextRun.Local().Format(time.RFC3339))
		}
		if !t.LastRun.IsZero() {
			fmt.Fprintf(out, "Last run: %s  status=%s  runs=%d  thread=%s\n", t.LastRun.Local().Format(time.RFC3339), t.LastStatus, t.RunCount, t.LastThread)
		}
		if t.LastError != "" {
			fmt.Fprintf(out, "Error:    %s\n", t.LastError)
		}
		fmt.Fprintf(out, "Prompt:   %s\n", t.Prompt)
		return nil

	case "edit":
		if len(args) < 2 {
			return errors.New("usage: hive schedule edit <id> [flags]")
		}
		id := args[1]
		fs := flag.NewFlagSet("schedule edit <id>", flag.ContinueOnError)
		name := fs.String("name", "", "task name")
		prompt := fs.String("prompt", "", "prompt to send")
		cronExpr := fs.String("cron", "", "5-field cron expression or @hourly/@daily/@weekly")
		intervalStr := fs.String("interval", "", "repeat interval duration (e.g. 5m, 1h)")
		runAtStr := fs.String("at", "", "one-shot RFC3339 timestamp")
		target := fs.String("target", "", "new_thread | reuse_thread | fresh_session")
		threadID := fs.String("thread", "", "target thread ID for reuse_thread/fresh_session")
		delivery := fs.String("delivery", "", "queue | steer_or_start")
		providerName := fs.String("provider", "", "provider override")
		modelName := fs.String("model", "", "model override")
		effort := fs.String("effort", "", "reasoning effort override")
		mode := fs.String("mode", "", "permission mode ("+modeNames+")")
		silent := fs.Bool("silent", true, "settle silently when reply is empty")
		if err := parseOptions(fs, afterID(args[1:]), out); err != nil {
			return err
		}
		if err := checkMode(*mode); err != nil {
			return err
		}
		var patch schedule.Patch
		visited := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
		if visited["name"] {
			patch.Name = name
		}
		if visited["prompt"] {
			patch.Prompt = prompt
		}
		if visited["provider"] {
			patch.Provider = providerName
		}
		if visited["model"] {
			patch.Model = modelName
		}
		if visited["effort"] {
			patch.Effort = effort
		}
		if visited["mode"] {
			patch.Mode = mode
		}
		if visited["thread"] {
			patch.ThreadID = threadID
		}
		if visited["silent"] {
			patch.SilentSettle = silent
		}
		if visited["target"] {
			v := schedule.TargetKind(*target)
			patch.Target = &v
		}
		if visited["delivery"] {
			v := schedule.DeliveryMode(*delivery)
			patch.Delivery = &v
		}
		if visited["cron"] {
			k := schedule.KindCron
			patch.Kind = &k
			patch.Cron = cronExpr
		}
		if visited["interval"] {
			d, err := time.ParseDuration(strings.TrimSpace(*intervalStr))
			if err != nil {
				return fmt.Errorf("invalid --interval: %w", err)
			}
			k := schedule.KindInterval
			secs := int64(d / time.Second)
			patch.Kind = &k
			patch.IntervalSeconds = &secs
		}
		if visited["at"] {
			ts, err := time.Parse(time.RFC3339, strings.TrimSpace(*runAtStr))
			if err != nil {
				return fmt.Errorf("invalid --at timestamp: %w", err)
			}
			k := schedule.KindOnce
			u := ts.UTC()
			patch.Kind = &k
			patch.RunAt = &u
		}
		updated, err := store.Update(ctx, id, patch, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Updated schedule %s (%s)\n", updated.ID, updated.Name)
		return nil

	case "pause":
		id, err := parseID("schedule pause <id>", args[1:], out)
		if err != nil {
			return err
		}
		p := true
		updated, err := store.Update(ctx, id, schedule.Patch{Paused: &p}, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Paused schedule %s (%s)\n", updated.ID, updated.Name)
		return nil

	case "resume":
		id, err := parseID("schedule resume <id>", args[1:], out)
		if err != nil {
			return err
		}
		p := false
		updated, err := store.Update(ctx, id, schedule.Patch{Paused: &p}, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Resumed schedule %s (%s)  next=%s\n", updated.ID, updated.Name, updated.NextRun.Local().Format(time.RFC3339))
		return nil

	case "delete", "rm":
		id, err := parseID("schedule delete <id>", args[1:], out)
		if err != nil {
			return err
		}
		ok, err := store.Delete(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("schedule %q not found", id)
		}
		fmt.Fprintf(out, "Deleted schedule %s\n", id)
		return nil

	case "run":
		id, err := parseID("schedule run <id>", args[1:], out)
		if err != nil {
			return err
		}
		if exec == nil {
			return errors.New("schedule run requires an active host")
		}
		runner := &automation.Scheduler{
			Store:    store,
			Dispatch: automation.HostDispatcher{Host: exec},
		}
		updated, res, err := runner.RunNow(ctx, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Ran schedule %s  status=%s  thread=%s\n", updated.ID, updated.LastStatus, res.ThreadID)
		if res.Reply != "" {
			fmt.Fprintln(out, res.Reply)
		}
		return nil

	default:
		return fmt.Errorf("unknown schedule command %q\n\n%s", args[0], scheduleUsage)
	}
}

const modeNames = "default|plan|accept-edits|workspace-write|auto|full-access"

// checkMode accepts the spellings that automation.HostDispatcher understands.
// It starts a run with any other mode as if none had been chosen.
func checkMode(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "plan", "auto",
		"accept-edits", "accept_edits", "acceptedits", "edits",
		"workspace-write", "workspace_write",
		"full-access", "full_access", "bypass", "bypasspermissions", "dangerous":
		return nil
	}
	return fmt.Errorf("unknown permission mode %q (valid: %s)", raw, modeNames)
}

func scheduleSpec(t schedule.Task) string {
	switch t.Kind {
	case schedule.KindCron:
		return t.Cron
	case schedule.KindInterval:
		return fmt.Sprintf("every %s", time.Duration(t.IntervalSeconds)*time.Second)
	case schedule.KindOnce:
		return t.RunAt.Local().Format(time.RFC3339)
	default:
		return string(t.Kind)
	}
}
