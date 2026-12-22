package terminal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/check"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

const hkURL = "https://hk.jdx.dev"

// Checks abstracts local check rule storage, config discovery, Git snapshots,
// and check execution for the interactive REPL.
type Checks interface {
	Rule(project string) (check.Rule, error)
	SetRule(ctx context.Context, project string, rule check.Rule) error
	Config(ctx context.Context, dir string) (check.Config, error)
	Snapshot(ctx context.Context, dir string) (check.Snapshot, error)
	Changed(ctx context.Context, dir string, before, after check.Snapshot) (files []string, changed bool, err error)
	Run(ctx context.Context, dir string, rule check.Rule, cfg check.Config, files []string) check.Result
	Installed() bool
}

type checkLoop struct {
	baseDir  string
	hasBase  bool
	baseSnap check.Snapshot
	attempts int
	repair   string
	label    string
}

func (s *checkLoop) reset() {
	*s = checkLoop{}
}

func (s *checkLoop) stopRepair() {
	s.attempts = 0
	s.repair = ""
	s.label = ""
}

func (s *checkLoop) takeRepair() (prompt, label string, attempt int, ok bool) {
	if s.repair == "" {
		return "", "", 0, false
	}
	p, l, a := s.repair, s.label, s.attempts
	s.repair = ""
	return p, l, a, true
}

type checkBefore struct {
	active       bool
	problem      error
	project      string
	dir          string
	rule         check.Rule
	snap         check.Snapshot
	configDigest string
	isRepair     bool
}

func (c Client) showCheckHint(ctx context.Context, d dialogue) {
	if c.Checks == nil || d.scratch || d.dir == "" {
		return
	}
	rule, err := c.Checks.Rule(d.dir)
	if err != nil || rule.Decided() {
		return
	}
	cfg, err := c.Checks.Config(ctx, d.workDir())
	if err != nil || cfg.Path == "" || !c.Checks.Installed() {
		return
	}
	fmt.Fprintln(c.Out, c.style().dim(field(path.Base(cfg.Path))+" found · /check on runs hk check after turns that change files"))
}

func (c Client) handleCheck(ctx context.Context, d dialogue, state *checkLoop, arg string) {
	st := c.style()
	if c.Checks == nil {
		fmt.Fprintln(c.Err, "Checks are unavailable in this session")
		return
	}
	if d.scratch || d.dir == "" {
		fmt.Fprintln(c.Err, "Checks are unavailable in a scratch workspace")
		return
	}
	project, runDir := d.dir, d.workDir()
	sub, rest := split(arg)
	switch sub {
	case "":
		rule, err := c.Checks.Rule(project)
		if err != nil {
			fmt.Fprintln(c.Err, st.errorLine(err.Error()))
			return
		}
		cfg, cfgErr := c.Checks.Config(ctx, runDir)
		installed := c.Checks.Installed()
		switch {
		case rule.Off:
			line := "Checks  off"
			if cfg.Path != "" {
				line += "  config=" + field(cfg.Path)
			}
			fmt.Fprintln(c.Out, line)
		case rule.Command != "":
			fmt.Fprintf(c.Out, "Checks  on  command=%s\n", field(rule.Command))
		case rule.Digest != "":
			line := "Checks  on  hk check"
			if cfg.Path != "" {
				line += "  config=" + field(cfg.Path)
			}
			fmt.Fprintln(c.Out, line)
			switch {
			case cfgErr != nil:
				fmt.Fprintln(c.Out, st.yellow("Config error: "+Safe(cfgErr.Error())))
			case cfg.Path == "":
				fmt.Fprintln(c.Out, st.yellow("No hk config found in this repository."))
			case cfg.Digest != rule.Digest:
				fmt.Fprintln(c.Out, st.yellow("Config changed since allowed — review it and run /check on to re-enable."))
			}
			if !installed {
				fmt.Fprintln(c.Out, st.yellow("hk is not installed ("+hkURL+")."))
			}
		default:
			if cfgErr != nil {
				fmt.Fprintln(c.Out, "Checks  not set")
				fmt.Fprintln(c.Out, st.yellow("Config error: "+Safe(cfgErr.Error())))
				return
			}
			if cfg.Path != "" {
				fmt.Fprintf(c.Out, "Checks  not set  hk check  config=%s\n", field(cfg.Path))
				if !installed {
					fmt.Fprintln(c.Out, st.yellow("hk is not installed ("+hkURL+"). Install hk or run /check on <command>."))
				} else {
					fmt.Fprintln(c.Out, st.dim("Run /check on to allow hk check, /check on <command>, or /check off."))
				}
			} else {
				fmt.Fprintln(c.Out, "Checks  not set  (no hk config found)")
				fmt.Fprintln(c.Out, st.dim("Run /check on <command> for a custom check, or /check off."))
			}
		}
	case "on":
		// Without Git there is no way to tell which turns changed files.
		if _, err := c.Checks.Snapshot(ctx, runDir); err != nil {
			fmt.Fprintln(c.Err, st.errorLine("Checks need a Git repository: "+err.Error()))
			return
		}
		if rest != "" {
			if err := c.Checks.SetRule(ctx, project, check.Rule{Command: rest}); err != nil {
				fmt.Fprintln(c.Err, st.errorLine(err.Error()))
				return
			}
			fmt.Fprintf(c.Out, "Checks enabled: %s\n", field(rest))
			fmt.Fprintln(c.Out, st.dim("Runs with your permissions after turns that change files, including on unreviewed agent edits."))
			return
		}
		cfg, err := c.Checks.Config(ctx, runDir)
		if err != nil {
			fmt.Fprintln(c.Err, st.errorLine(err.Error()))
			return
		}
		if cfg.Path == "" {
			fmt.Fprintln(c.Err, "No hk config found; run /check on <command> to use a custom command.")
			return
		}
		if !c.Checks.Installed() {
			fmt.Fprintf(c.Err, "hk is not installed (%s). Install hk or run /check on <command>.\n", hkURL)
			return
		}
		if err := c.Checks.SetRule(ctx, project, check.Rule{Digest: cfg.Digest}); err != nil {
			fmt.Fprintln(c.Err, st.errorLine(err.Error()))
			return
		}
		fmt.Fprintf(c.Out, "Checks enabled for %s\n", field(cfg.Path))
		fmt.Fprintln(c.Out, st.dim("Commands in this config run with your permissions after turns that change files, including on unreviewed agent edits."))
	case "off":
		if rest != "" {
			fmt.Fprintln(c.Err, "/check [on [command]|off]")
			return
		}
		if err := c.Checks.SetRule(ctx, project, check.Rule{Off: true}); err != nil {
			fmt.Fprintln(c.Err, st.errorLine(err.Error()))
			return
		}
		state.reset()
		fmt.Fprintln(c.Out, st.dim("Checks disabled for this project."))
	default:
		fmt.Fprintln(c.Err, "/check [on [command]|off]")
	}
}

func (c Client) beforeCheck(ctx context.Context, d dialogue, q host.Request, isRepair bool) checkBefore {
	b := checkBefore{isRepair: isRepair}
	if c.Checks == nil || q.Op != host.Send || q.Detach || q.Submit.Plan || d.access.plan || d.scratch || q.Submit.Scratch || d.dir == "" {
		return b
	}
	rule, err := c.Checks.Rule(d.dir)
	if err != nil {
		b.problem = err
		return b
	}
	if !rule.Enabled() {
		return b
	}
	dir := d.workDir()
	b.active = true
	b.project = d.dir
	b.dir = dir
	b.rule = rule
	b.snap, b.problem = c.Checks.Snapshot(ctx, dir)
	if rule.Command == "" {
		if cfg, err := c.Checks.Config(ctx, dir); err == nil {
			b.configDigest = cfg.Digest
		}
	}
	return b
}

func (c Client) afterCheck(ctx context.Context, turn Client, state *checkLoop, before checkBefore, r host.Response, turnErr error) {
	st := turn.style()
	if before.problem != nil {
		state.stopRepair()
		fmt.Fprintln(turn.Err, st.yellow("⚠ Checks unavailable: "+field(before.problem.Error())))
		return
	}
	if !before.active {
		return
	}
	var t domain.Turn
	if turnErr == nil && r.Outcome != nil {
		t = r.Outcome.Turn
	}
	runDir, turnBefore := before.dir, before.snap
	if dir := cmp.Or(t.At.Directory, t.At.Project); dir != "" && dir != runDir {
		runDir, turnBefore = dir, check.Snapshot{Head: t.Before.Head}
	}
	// Files stay pending until a check covers them, even when this turn was
	// interrupted or its changes could not be listed.
	keepBase := func() {
		if !state.hasBase || state.baseDir != runDir {
			state.baseDir, state.baseSnap, state.hasBase = runDir, turnBefore, true
		}
	}
	if t.Status != domain.Completed || t.Plan {
		keepBase()
		if before.isRepair {
			state.stopRepair()
		}
		return
	}

	label := before.rule.Label()
	if t.At.Project != "" && t.At.Project != before.project {
		state.stopRepair()
		fmt.Fprintln(turn.Err, st.yellow("⚠ "+field(label)+" skipped: this conversation moved to another project"))
		return
	}
	checkCtx, stopWatch := turn.watchCancel(ctx)
	defer stopWatch()
	cancelled := func() bool {
		if checkCtx.Err() == nil {
			return false
		}
		if ctx.Err() == nil {
			fmt.Fprintf(turn.Err, "%s\n", st.dim(field(label)+" cancelled."))
		}
		state.stopRepair()
		return true
	}
	unavailable := func(err error) {
		keepBase()
		if cancelled() {
			return
		}
		state.stopRepair()
		fmt.Fprintln(turn.Err, st.yellow("⚠ "+field(label)+" unavailable: "+Safe(err.Error())))
	}
	afterSnap, err := c.Checks.Snapshot(checkCtx, runDir)
	if err != nil {
		unavailable(err)
		return
	}
	_, turnChanged, err := c.Checks.Changed(checkCtx, runDir, turnBefore, afterSnap)
	if err != nil {
		unavailable(err)
		return
	}
	if !turnChanged {
		if before.isRepair {
			fmt.Fprintf(turn.Err, "%s\n", st.yellow(fmt.Sprintf("✗ %s still failing (repair made no file changes)", field(label))))
			state.stopRepair()
		}
		return
	}
	keepBase()
	files, _, err := c.Checks.Changed(checkCtx, runDir, state.baseSnap, afterSnap)
	if err != nil {
		unavailable(err)
		return
	}

	var cfg check.Config
	if before.rule.Command == "" {
		cfg, err = c.Checks.Config(checkCtx, runDir)
		if err == nil && cfg.Path == "" {
			err = errors.New("config file not found")
		}
		if err != nil {
			unavailable(err)
			return
		}
	}
	// Another terminal may have turned checks off while the turn was running.
	if rule, err := c.Checks.Rule(before.project); err != nil {
		unavailable(err)
		return
	} else if rule != before.rule {
		state.stopRepair()
		fmt.Fprintln(turn.Err, st.dim("· "+field(label)+" skipped (check setting changed)"))
		return
	}
	if before.rule.Command == "" {
		if cfg.Digest != before.rule.Digest {
			// Only a DANGEROUS turn that started from the allowed config in
			// this same directory can have changed it with full access. A new
			// worktree can hold another branch's config that nobody reviewed.
			if t.At.Permission == policy.Bypass && runDir == before.dir && before.configDigest == before.rule.Digest {
				updated := before.rule
				updated.Digest = cfg.Digest
				if err := c.Checks.SetRule(checkCtx, before.project, updated); err != nil {
					fmt.Fprintf(turn.Err, "%s\n", st.yellow("⚠ Could not update allowed hk config digest: "+Safe(err.Error())))
					state.stopRepair()
					return
				}
				fmt.Fprintln(turn.Err, st.yellow("⚠ hk config changed in this DANGEROUS turn; running the new version"))
			} else {
				fmt.Fprintf(turn.Err, "%s\n", st.yellow("⚠ hk config changed since it was allowed; review it and run /check on"))
				state.stopRepair()
				return
			}
		}
	}

	res, elapsed := turn.runCheck(checkCtx, runDir, before.rule, cfg, files)
	if cancelled() {
		return
	}

	switch res.Status {
	case check.Passed:
		state.hasBase = false
		state.baseDir = ""
		state.baseSnap = check.Snapshot{}
		state.stopRepair()
		fmt.Fprintf(turn.Err, "%s\n", st.green(fmt.Sprintf("✓ %s passed (%.1fs)", field(label), elapsed.Seconds())))
	case check.Skipped:
		state.hasBase = false
		state.baseDir = ""
		state.baseSnap = check.Snapshot{}
		state.stopRepair()
		reason := res.Reason
		if reason == "" {
			reason = "no matching files"
		}
		fmt.Fprintf(turn.Err, "%s\n", st.dim(fmt.Sprintf("· %s skipped (%s)", field(label), field(reason))))
	case check.Failed:
		if len(res.Steps) == 0 {
			reason := res.Reason
			if reason == "" {
				reason = "no failed steps reported"
			}
			fmt.Fprintf(turn.Err, "%s\n", st.yellow(fmt.Sprintf("⚠ %s unavailable: %s", field(label), Safe(reason))))
			state.stopRepair()
			return
		}
		names := make([]string, len(res.Steps))
		for i, s := range res.Steps {
			name := field(s.Name)
			if name == "" {
				name = "(unnamed)"
			}
			names[i] = name
		}
		stepList := strings.Join(names, ", ")
		if state.attempts < check.MaxRepairs {
			state.attempts++
			state.repair = res.Prompt(label, state.attempts)
			state.label = label
			fmt.Fprintf(turn.Err, "%s\n", st.red(fmt.Sprintf("✗ %s failed: %s — sending repair (%d/%d)", field(label), stepList, state.attempts, check.MaxRepairs)))
		} else {
			state.stopRepair()
			fmt.Fprintf(turn.Err, "%s\n", st.red(fmt.Sprintf("✗ %s failed: %s — stopped after %d repair attempts", field(label), stepList, check.MaxRepairs)))
		}
	default:
		reason := res.Reason
		if reason == "" {
			reason = "check unavailable"
		}
		fmt.Fprintf(turn.Err, "%s\n", st.yellow(fmt.Sprintf("⚠ %s unavailable: %s", field(label), Safe(reason))))
		state.stopRepair()
	}
}

func (c Client) runCheck(ctx context.Context, dir string, rule check.Rule, cfg check.Config, files []string) (check.Result, time.Duration) {
	spin := startSpinnerWithWidth(c.Err, c.style(), c.ANSI, "Running "+truncateCells(field(rule.Label()), 32), 0, c.Width)
	defer spin.stop()
	started := time.Now()
	res := c.Checks.Run(ctx, dir, rule, cfg, files)
	return res, time.Since(started)
}

// watchCancel returns a context that Ctrl+C or Esc cancels until stop is called.
func (c Client) watchCancel(ctx context.Context) (context.Context, func()) {
	watched, cancel := context.WithCancel(ctx)
	var pressed <-chan struct{}
	if panel := c.composer(); panel != nil {
		pressed = panel.interrupt
	}
	drainInterrupts(c.Interrupts)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-watched.Done():
		case <-c.Interrupts:
		case <-pressed:
		}
		cancel()
	}()
	return watched, func() {
		cancel()
		<-done
		drainInterrupts(c.Interrupts)
	}
}
