package updater

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/upgrade"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}
func TestDiscovery(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, ".local", "bin")
	t.Setenv("PATH", bin)
	l := Local{Home: home}
	if _, err := l.Inspect("claude"); !errors.Is(err, upgrade.ErrMissing) {
		t.Fatal(err)
	}
	agy := filepath.Join(bin, "agy")
	if native(agy) {
		t.Fatal("missing binary")
	}
	write(t, agy, "xyz")
	if native(agy) {
		t.Fatal("too short")
	}
	write(t, agy, "#!/bin/sh\n")
	if _, err := l.Inspect("agy"); !errors.Is(err, upgrade.ErrUnknown) {
		t.Fatal("wrapper accepted", err)
	}
	write(t, agy, "\x7fELF")
	if p, err := l.Inspect("agy"); err != nil || p.Method != "native" || p.Program != agy {
		t.Fatal(p, err)
	}
	claude := filepath.Join(bin, "claude")
	if err := syscall.Mkfifo(claude, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Inspect("claude"); !errors.Is(err, upgrade.ErrUnknown) {
		t.Fatal("special file accepted", err)
	}
	pi := filepath.Join(home, ".pi", "agent")
	launcher := filepath.Join(pi, "bin", "pi")
	write(t, launcher, "#!/bin/sh\n")
	if err := os.Symlink(launcher, filepath.Join(bin, "pi")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Inspect("pi"); !errors.Is(err, upgrade.ErrUnknown) {
		t.Fatal(err)
	}
	write(t, filepath.Join(pi, "install", "current-version"), "1.2.3\n")
	if p, err := l.Inspect("pi"); err != nil || !slices.Equal(p.Args, []string{"update", "--self", "--no-approve"}) {
		t.Fatal(p, err)
	}
	real := filepath.Join(home, ".local", "Caskroom", "codex", "1", "codex")
	write(t, real, "\xcf\xfa\xed\xfe")
	if err := os.Symlink(real, filepath.Join(bin, "codex")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Inspect("codex"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatal(err)
	}
	t.Chdir(bin)
	t.Setenv("PATH", ".")
	t.Setenv("GODEBUG", "execerrdot=1")
	if _, err := l.Inspect("agy"); err == nil {
		t.Fatal("relative executable accepted")
	}
}

type readyWriter struct{ cancel context.CancelFunc }

func (w readyWriter) Write(p []byte) (int, error) { w.cancel(); return len(p), nil }
func TestExecuteUsesFixedArgumentsAndFilteredEnvironment(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_SECRET", "must-not-be-forwarded")
	t.Setenv("PI_SELF_UPDATE_COMMAND", "untrusted")
	t.Setenv("PATH", home)
	var logs bytes.Buffer
	l := Local{Home: home, Output: &logs, PiDir: filepath.Join(home, "pi dir")}
	if err := l.Execute(t.Context(), upgrade.Plan{Program: "pi"}); err == nil {
		t.Fatal("relative path accepted")
	}
	tool := filepath.Join(home, "tool with space")
	write(t, tool, "#!/bin/sh\nprintf '%s\\n' \"$HOME\" \"$PWD\" \"$PI_CODING_AGENT_DIR\" \"$HIVE_SECRET\" \"$PI_SELF_UPDATE_COMMAND\" \"$1\" \"$2\"\n")
	p := upgrade.Plan{Provider: "pi", Program: tool, Args: []string{"update", "ignored; exit 2"}}
	if err := l.Execute(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); got != strings.Join([]string{home, home, l.PiDir, "", "", "update", "ignored; exit 2", ""}, "\n") {
		t.Fatalf("%q", got)
	}
	write(t, tool, "#!/bin/sh\nexit 7\n")
	if err := l.Execute(t.Context(), p); err == nil {
		t.Fatal("ignored exit code")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	l.Output = readyWriter{cancel}
	write(t, tool, "#!/bin/sh\nprintf 'ready\\n'\nexec /bin/sleep 20\n")
	if err := l.Execute(ctx, p); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
