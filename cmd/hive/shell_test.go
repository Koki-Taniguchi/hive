package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestInteractiveBangShellEndToEnd(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(homeDir, 0700); err != nil {
		t.Fatal(err)
	}
	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "marker.txt"), []byte("hello-project\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HIVE_HOME", homeDir)
	t.Setenv("HIVE_MANAGED_POLICY", "")
	t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")
	t.Setenv("HIVE_TEST_SECRET", "env-secret-must-not-leak")

	var got []usecase.Submit
	api := stubPolicyHost(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			got = append(got, q.Submit)
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
				Key:    q.Submit.Key,
				Prompt: q.Submit.Text,
				Status: domain.Completed,
				At:     policy.Anchor{Thread: q.Submit.ThreadID(), Project: projDir, Target: policy.Target{Provider: "codex"}},
				Reply:  domain.Turn{}.Reply,
			}}}, nil
		}
		return host.Response{}, nil
	})

	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString("!cat marker.txt && printf 'HIVE=%s\\n' \"$HIVE_TEST_SECRET\"\nexplain marker\n/exit\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	code := endpoints{
		connect:     func(string) (host.Executor, error) { return api, nil },
		interactive: true,
	}.run(t.Context(), []string{"--no-orch", "-C", projDir}, in, &out, &stderr)
	if code != 0 {
		t.Fatalf("run failed (%d): %s", code, stderr.String())
	}
	if len(got) != 2 || got[1].Text != "explain marker" || got[1].ShellContext != "" {
		t.Fatalf("unexpected model turns: %+v", got)
	}
	if !strings.HasPrefix(got[0].Text, "!cat marker.txt") ||
		!strings.Contains(got[0].ShellContext, "<user_shell_command>") ||
		!strings.Contains(got[0].ShellContext, "hello-project") ||
		!strings.Contains(got[0].ShellContext, "HIVE=") ||
		strings.Contains(got[0].ShellContext, "env-secret-must-not-leak") {
		t.Fatalf("unexpected attached turn prompt:\n%s", got[0].Text)
	}
}

func TestManagedPolicyBlocksInteractiveBangShell(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(homeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "managed-policy.json"), []byte(`{"version":1,"allow_worktree_commands":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	projDir := t.TempDir()
	sentinel := filepath.Join(projDir, "ran.txt")

	t.Setenv("HIVE_HOME", homeDir)
	t.Setenv("HIVE_MANAGED_POLICY", "")
	t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")

	api := stubPolicyHost(func(_ context.Context, _ host.Request, _ host.Events) (host.Response, error) {
		return host.Response{}, nil
	})
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString("!touch ran.txt\n/exit\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	code := endpoints{
		connect:     func(string) (host.Executor, error) { return api, nil },
		interactive: true,
	}.run(t.Context(), []string{"--no-orch", "-C", projDir}, in, &out, &stderr)
	if code != 0 {
		t.Fatalf("run failed (%d): %s", code, stderr.String())
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("command executed despite managed policy allow_worktree_commands=false")
	}
	if !strings.Contains(stderr.String(), "disabled by managed policy") {
		t.Fatalf("expected managed policy error, got %q", stderr.String())
	}
}

func TestNonInteractivePrintAndCorruptManagedPolicyNeverRunBangShell(t *testing.T) {
	// 1. Non-interactive -p "!touch ..." must never execute locally.
	homeDir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(homeDir, 0700); err != nil {
		t.Fatal(err)
	}
	projDir := t.TempDir()
	sentinel := filepath.Join(projDir, "non-interactive.txt")
	t.Setenv("HIVE_HOME", homeDir)
	t.Setenv("HIVE_MANAGED_POLICY", "")
	t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")

	var got []usecase.Submit
	api := stubPolicyHost(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			got = append(got, q.Submit)
			return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
				Key:    q.Submit.Key,
				Prompt: q.Submit.Text,
				Status: domain.Completed,
				At:     policy.Anchor{Thread: q.Submit.ThreadID(), Project: projDir, Target: policy.Target{Provider: "codex"}},
			}}}, nil
		}
		return host.Response{}, nil
	})
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var out, stderr bytes.Buffer
	code := endpoints{
		connect:     func(string) (host.Executor, error) { return api, nil },
		interactive: false,
	}.run(t.Context(), []string{"-p", "-C", projDir, "!touch non-interactive.txt"}, in, &out, &stderr)
	if code != 0 {
		t.Fatalf("print run failed (%d): %s", code, stderr.String())
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("non-interactive -p executed bang shell command")
	}
	if len(got) != 1 || got[0].Text != "!touch non-interactive.txt" {
		t.Fatalf("unexpected print prompt: %+v", got)
	}

	// 2. Mid-session corrupted managed-policy.json fails closed on !.
	in2, err := os.CreateTemp(t.TempDir(), "stdin2")
	if err != nil {
		t.Fatal(err)
	}
	defer in2.Close()
	if err := os.WriteFile(filepath.Join(homeDir, "managed-policy.json"), []byte(`{invalid`), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	stderr.Reset()
	code = endpoints{
		connect:     func(string) (host.Executor, error) { return api, nil },
		interactive: true,
	}.run(t.Context(), []string{"-C", projDir}, in2, &out, &stderr)
	if code == 0 {
		t.Fatal("expected fail-closed non-zero exit on invalid managed policy")
	}
}
