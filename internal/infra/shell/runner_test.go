package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	coreshell "github.com/Koki-Taniguchi/hive/internal/shell"
)

func TestRunnerStdoutStderrExitCodeAndEnvScrub(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIVE_TEST_SECRET", "must-not-leak")
	t.Setenv("OSC7577_TOKEN", "must-not-leak-resume-token")

	r := Runner{Timeout: 5 * time.Second}
	res, err := r.Run(t.Context(), dir, `pwd; printf "out-line\n"; printf "err-line\n" >&2; printf "secret=%s token=%s\n" "$HIVE_TEST_SECRET" "$OSC7577_TOKEN"; exit 7`)
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.ExitCode != 7 || res.Cancelled || res.TimedOut {
		t.Fatalf("unexpected result status: %+v", res)
	}
	if !strings.Contains(res.Stdout, "out-line") || strings.Contains(res.Stdout, "must-not-leak") || !strings.Contains(res.Stdout, "secret= token=\n") {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}
	if strings.TrimSpace(res.Stderr) != "err-line" {
		t.Fatalf("unexpected stderr: %q", res.Stderr)
	}
}

func TestRunnerValidation(t *testing.T) {
	r := Runner{}
	if _, err := r.Run(t.Context(), "relative/dir", "echo hi"); err == nil {
		t.Fatal("expected error for relative dir")
	}
	if _, err := r.Run(t.Context(), t.TempDir(), "   "); err == nil {
		t.Fatal("expected error for empty command")
	}
	if _, err := r.Run(t.Context(), t.TempDir(), "echo hi\x00"); err == nil {
		t.Fatal("expected error for NUL in command")
	}
	if _, err := r.Run(t.Context(), t.TempDir()+"/nonexistent-subdir", "echo hi"); err == nil {
		t.Fatal("expected error for missing directory")
	}
}

func TestRunnerCancellationAndTimeout(t *testing.T) {
	dir := t.TempDir()

	// Pre-cancelled context returns Cancelled immediately without running.
	preCtx, preCancel := context.WithCancel(t.Context())
	preCancel()
	res, err := (Runner{}).Run(preCtx, dir, "echo should-not-run")
	if err != nil || !res.Cancelled || res.Stdout != "" {
		t.Fatalf("pre-cancelled = (%+v, %v)", res, err)
	}

	// Active cancellation kills the command and its process group promptly.
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	res, err = (Runner{Timeout: 10 * time.Second}).Run(ctx, dir, "sleep 30")
	if err != nil || !res.Cancelled || res.TimedOut {
		t.Fatalf("cancelled = (%+v, %v)", res, err)
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("cancellation took too long: %v", elapsed)
	}

	// Timeout returns TimedOut=true and exit 124.
	res, err = (Runner{Timeout: 120 * time.Millisecond}).Run(t.Context(), dir, "sleep 30")
	if err != nil || !res.TimedOut || res.Cancelled || res.ExitCode != 124 {
		t.Fatalf("timeout = (%+v, %v)", res, err)
	}
}

func TestRunnerBoundedCapture(t *testing.T) {
	dir := t.TempDir()
	// Generate ~150 KiB of output (> MaxCaptureBytes = 64 KiB) with head and tail markers.
	cmd := `printf 'HEAD_MARKER\n'; i=0; while [ "$i" -lt 2500 ]; do printf '012345678901234567890123456789012345678901234567890123456789\n'; i=$((i+1)); done; printf 'TAIL_MARKER\n'`
	res, err := (Runner{Timeout: 10 * time.Second}).Run(t.Context(), dir, cmd)
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.ExitCode != 0 || !res.StdoutTruncated {
		t.Fatalf("expected truncated exit 0, got exit=%d truncated=%v", res.ExitCode, res.StdoutTruncated)
	}
	if !strings.Contains(res.Stdout, "HEAD_MARKER") || !strings.Contains(res.Stdout, "TAIL_MARKER") || !strings.Contains(res.Stdout, "truncated") {
		t.Fatalf("expected head+tail markers in bounded output (len=%d)", len(res.Stdout))
	}
	if len(res.Stdout) > coreshell.MaxCaptureBytes+64 {
		t.Fatalf("captured stdout too large: %d", len(res.Stdout))
	}
}

func TestRunnerWaitDelayNoDataRace(t *testing.T) {
	dir := t.TempDir()
	// Background child writes continuously while /bin/sh exits immediately,
	// triggering exec.ErrWaitDelay and testing captureBuffer synchronization.
	cmd := `(while true; do echo spam; done) &`
	res, err := (Runner{Timeout: 10 * time.Second}).Run(t.Context(), dir, cmd)
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d", res.ExitCode)
	}
}
