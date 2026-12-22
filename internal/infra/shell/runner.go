// Package shell executes user-typed local shell commands in a project
// directory with process-group isolation, bounded stream capture, timeout,
// cancellation, and environment scrubbing.
package shell

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	coreshell "github.com/Koki-Taniguchi/hive/internal/shell"
)

const (
	defaultTimeout  = 2 * time.Minute
	cancelWaitDelay = 2 * time.Second
)

// Runner executes local shell commands via /bin/sh -c in an isolated process group.
type Runner struct {
	Timeout time.Duration
}

// Run executes command in dir, capturing bounded stdout and stderr separately.
func (r Runner) Run(ctx context.Context, dir, command string) (coreshell.Result, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return coreshell.Result{}, errors.New("working directory must be an absolute path")
	}
	if strings.TrimSpace(command) == "" || strings.ContainsRune(command, '\x00') {
		return coreshell.Result{}, coreshell.ErrInvalidCommand
	}
	if err := ctx.Err(); err != nil {
		return coreshell.Result{Command: command, Dir: dir, Cancelled: true, ExitCode: 130}, nil
	}

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = scrubbedEnv(os.Environ())
	// nil Stdin connects to os.DevNull so commands never read from the REPL tty.
	stdout := newCaptureBuffer(coreshell.MaxCaptureBytes)
	stderr := newCaptureBuffer(coreshell.MaxCaptureBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	started := time.Now()
	err := runGroup(runCtx, cmd)
	elapsed := time.Since(started)

	outStr, outTrunc := stdout.snapshot()
	errStr, errTrunc := stderr.snapshot()
	res := coreshell.Result{
		Command:         command,
		Dir:             dir,
		Stdout:          outStr,
		Stderr:          errStr,
		Duration:        elapsed,
		StdoutTruncated: outTrunc,
		StderrTruncated: errTrunc,
	}

	if ctx.Err() != nil {
		res.Cancelled = true
		res.ExitCode = exitCodeOf(err, 130)
		return res, nil
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = exitCodeOf(err, 124)
		return res, nil
	}
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		if cmd.ProcessState != nil {
			res.ExitCode = cmd.ProcessState.ExitCode()
		}
		return res, nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		res.ExitCode = exit.ExitCode()
		return res, nil
	}
	return coreshell.Result{}, err
}

func exitCodeOf(err error, fallback int) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if code := exit.ExitCode(); code > 0 {
			return code
		}
	}
	return fallback
}

func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	cmd.WaitDelay = cancelWaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	signal := func(sig syscall.Signal) error {
		err := syscall.Kill(-cmd.Process.Pid, sig)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.Cancel = func() error { return signal(syscall.SIGTERM) }
	err := cmd.Run()
	if (ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay)) && cmd.Process != nil {
		_ = signal(syscall.SIGKILL)
	}
	return err
}

func scrubbedEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, pair := range env {
		if strings.HasPrefix(pair, "HIVE_") || strings.HasPrefix(pair, "OSC7577_TOKEN=") {
			continue
		}
		out = append(out, pair)
	}
	return out
}

// captureBuffer preserves both the head (1/4) and tail (3/4) of a stream
// within max bytes so oversized output never exhausts memory.
type captureBuffer struct {
	mu        sync.Mutex
	headMax   int
	tailMax   int
	head      []byte
	tail      []byte
	truncated bool
}

func newCaptureBuffer(maxBytes int) *captureBuffer {
	headMax := maxBytes / 4
	tailMax := maxBytes - headMax
	return &captureBuffer{headMax: headMax, tailMax: tailMax}
}

func (c *captureBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := len(p)
	if len(c.head) < c.headMax {
		take := min(len(p), c.headMax-len(c.head))
		c.head = append(c.head, p[:take]...)
		p = p[take:]
	}
	if len(p) == 0 {
		return total, nil
	}
	if c.tailMax == 0 {
		c.truncated = true
		return total, nil
	}
	if len(p) >= c.tailMax {
		if len(c.tail) > 0 || len(p) > c.tailMax {
			c.truncated = true
		}
		c.tail = append(c.tail[:0], p[len(p)-c.tailMax:]...)
		return total, nil
	}
	if len(c.tail)+len(p) > c.tailMax {
		c.truncated = true
		drop := len(c.tail) + len(p) - c.tailMax
		copy(c.tail, c.tail[drop:])
		c.tail = c.tail[:len(c.tail)-drop]
	}
	c.tail = append(c.tail, p...)
	return total, nil
}

func (c *captureBuffer) snapshot() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.truncated {
		out := make([]byte, 0, len(c.head)+len(c.tail))
		out = append(out, c.head...)
		out = append(out, c.tail...)
		return string(out), false
	}
	const marker = "\n... (truncated) ...\n"
	out := make([]byte, 0, len(c.head)+len(marker)+len(c.tail))
	out = append(out, c.head...)
	out = append(out, marker...)
	out = append(out, c.tail...)
	return string(out), true
}
