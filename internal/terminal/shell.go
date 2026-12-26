package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/shell"
)

const shellHelp = `!<command>                Run local command and send its output to the agent
/shell                    List shell outputs that wait for the next prompt
/shell --show <index>     Preview one waiting shell output
/shell --remove <index>   Remove one waiting shell output
/shell --clear            Clear all waiting shell outputs`

// ShellRunner executes explicit user-typed "!" commands in the local workspace.
type ShellRunner interface {
	Run(ctx context.Context, dir, command string) (shell.Result, error)
}

// ShellPolicyCheck loads the active managed policy snapshot (fail-closed).
type ShellPolicyCheck func() (shell.PolicyState, error)

type shellInput uint8

const (
	shellIndirect shellInput = iota
	shellTyped
	shellConfirmPaste
)

// handleShellBang reports whether the command ran, and the message that sends
// its output to the agent. The message is empty if there is nothing to send.
func (c Client) handleShellBang(ctx context.Context, d *dialogue, in lineReader, line string, source shellInput) (ran bool, message string) {
	if full := lineinput.ImagePaths(line); full != line {
		line = full
		if source == shellTyped {
			source = shellConfirmPaste // the input box did not show the paths
		}
	}
	cmd, isShell, parseErr := shell.Parse(line)
	if !isShell {
		return false, ""
	}
	st := c.style()
	if source == shellIndirect {
		fmt.Fprintln(c.Err, st.yellow("Refused to run '!' command from pasted, queued, or restored input. Type ! first, then paste the command."))
		return false, ""
	}
	if parseErr != nil {
		fmt.Fprintln(c.Err, st.errorLine(parseErr.Error()))
		return false, ""
	}
	if cmd == "" {
		fmt.Fprintln(c.Err, "Usage: !<command>  Run a local shell command and send its output to the agent")
		return false, ""
	}
	if c.Shell == nil {
		fmt.Fprintln(c.Err, "Local shell commands are unavailable in this session")
		return false, ""
	}

	var polState shell.PolicyState
	var polErr error
	if c.ShellPolicy != nil {
		polState, polErr = c.ShellPolicy()
	}
	dir := d.workDir()
	// A one-turn model permission must not silently authorize an unsandboxed local shell.
	perm := d.access.current()
	if perm == policy.Bypass && (!d.access.dangerous || source == shellConfirmPaste) {
		perm = policy.Default
	}
	access := shell.EvaluateAccess(shell.AccessRequest{
		Interactive: c.Interactive,
		Scratch:     d.scratch,
		Worktree:    d.worktree,
		Dir:         dir,
		Plan:        d.access.plan,
		Permission:  perm,
		PolicyState: polState,
		PolicyErr:   polErr,
	})
	switch access.Decision {
	case shell.AccessDeny:
		fmt.Fprintln(c.Err, st.errorLine(access.Reason))
		return false, ""
	case shell.AccessConfirm:
		details, _ := json.Marshal(map[string]string{
			"command": cmd,
			"cwd":     dir,
		})
		dec := c.review(withDialogGrace(ctx), in, agent.Approval{
			Run:     "local",
			Action:  "local shell",
			Details: string(details),
		})
		if !dec.Allow {
			fmt.Fprintln(c.Err, st.dim("Local shell command cancelled."))
			return false, ""
		}
	}

	runCtx, stopWatch := c.watchCancel(ctx)
	defer stopWatch()
	spin := startSpinnerWithWidth(c.Err, st, c.ANSI, "Running ! "+truncateCells(field(cmd), 32), 0, c.Width)
	res, err := c.Shell.Run(runCtx, dir, cmd)
	spin.stop()
	if err != nil {
		if runCtx.Err() != nil && ctx.Err() == nil {
			fmt.Fprintln(c.Err, st.dim("! command cancelled."))
			return true, ""
		}
		fmt.Fprintln(c.Err, st.errorLine(err.Error()))
		return true, ""
	}

	c.renderShellStreams(res, st)
	if res.Cancelled {
		fmt.Fprintf(c.Err, "%s\n", st.dim(fmt.Sprintf("! cancelled (%.1fs) · output not sent", res.Duration.Seconds())))
		return true, ""
	}

	next, entry, dropped := d.shells.Add(res)
	d.shells = next

	var statusText string
	switch {
	case res.TimedOut:
		statusText = st.yellow(fmt.Sprintf("✗ timed out (exit %d, %.1fs)", res.ExitCode, res.Duration.Seconds()))
	case res.ExitCode == 0:
		statusText = st.green(fmt.Sprintf("✓ exit 0 (%.1fs)", res.Duration.Seconds()))
	default:
		statusText = st.red(fmt.Sprintf("✗ exit %d (%.1fs)", res.ExitCode, res.Duration.Seconds()))
	}
	meta := "sending output to the agent"
	if n := d.shells.Len(); n > 1 {
		meta = fmt.Sprintf("sending %d outputs to the agent", n)
	}
	if res.StdoutTruncated || res.StderrTruncated || entry.StdoutTruncated || entry.StderrTruncated {
		meta += " · output truncated"
	}
	if dropped > 0 {
		meta += fmt.Sprintf(" · dropped %d older", dropped)
	}
	fmt.Fprintf(c.Err, "%s %s\n", statusText, st.dim("· "+meta))
	if entry.Redacted {
		fmt.Fprintln(c.Err, st.yellow("Redacted potential secret values from the shell output."))
	}
	return true, "!" + entry.Command
}

func (c Client) renderShellStreams(res shell.Result, st style) {
	if res.Stdout != "" {
		outText, trunc := shell.SanitizeDisplay(res.Stdout, shell.MaxDisplayBytes)
		if outText != "" {
			fmt.Fprint(c.Out, outText)
			if !strings.HasSuffix(outText, "\n") {
				fmt.Fprintln(c.Out)
			}
			if trunc {
				fmt.Fprintln(c.Err, st.dim("(stdout display truncated)"))
			}
		}
	}
	if res.Stderr != "" {
		errText, trunc := shell.SanitizeDisplay(res.Stderr, shell.MaxDisplayBytes)
		if errText != "" {
			fmt.Fprintln(c.Err, st.dim("stderr:"))
			fmt.Fprint(c.Err, errText)
			if !strings.HasSuffix(errText, "\n") {
				fmt.Fprintln(c.Err)
			}
			if trunc {
				fmt.Fprintln(c.Err, st.dim("(stderr display truncated)"))
			}
		}
	}
}

func (c Client) handleShellSlash(d *dialogue, arg string) error {
	cmd, tail := split(arg)
	switch cmd {
	case "", "--list":
		if tail != "" {
			return errors.New(shellHelp)
		}
		for i, entry := range d.shells.Entries() {
			status := fmt.Sprintf("exit %d", entry.ExitCode)
			if entry.TimedOut {
				status = fmt.Sprintf("timed out (exit %d)", entry.ExitCode)
			}
			label := field(entry.Command)
			if len([]rune(label)) > 60 {
				label = string([]rune(label)[:60]) + "…"
			}
			fmt.Fprintf(c.Out, "%d  ! %s  [%s, %d B]\n", i+1, label, status, len(entry.Formatted))
		}
		fmt.Fprintf(c.Out, "Waiting shell outputs: %d  (%d / %d bytes)\n%s\n", d.shells.Len(), d.shells.Bytes(), shell.MaxBatchBytes, shellHelp)
		return nil
	case "--clear":
		if tail != "" {
			return errors.New(shellHelp)
		}
		d.shells = shell.Batch{}
		fmt.Fprintln(c.Out, "Cleared all waiting shell outputs")
		return nil
	case "--show", "--remove":
		n, err := strconv.Atoi(tail)
		if err != nil || strconv.Itoa(n) != tail {
			return shell.ErrIndex
		}
		if cmd == "--remove" {
			d.shells, err = d.shells.Remove(n)
			if err == nil {
				fmt.Fprintf(c.Out, "Removed shell output #%d\n", n)
			}
			return err
		}
		entry, err := d.shells.At(n)
		if err != nil {
			return err
		}
		fmt.Fprintf(c.Out, "%d  ! %s  [exit %d]\n", n, field(entry.Command), entry.ExitCode)
		fmt.Fprint(c.Out, Safe(entry.Formatted))
		if !strings.HasSuffix(entry.Formatted, "\n") {
			fmt.Fprintln(c.Out)
		}
		return nil
	default:
		return errors.New(shellHelp)
	}
}
