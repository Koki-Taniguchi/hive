package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestSplitCommandArgs(t *testing.T) {
	got := splitCommandArgs(`add --name "Daily check" --prompt 'Audit PRs' --cron "0 9 * * *"`)
	want := []string{"add", "--name", "Daily check", "--prompt", "Audit PRs", "--cron", "0 9 * * *"}
	if !slices.Equal(got, want) {
		t.Fatalf("splitCommandArgs() = %#v, want %#v", got, want)
	}
	if len(splitCommandArgs("   ")) != 0 {
		t.Fatal("expected empty slice for whitespace")
	}
}

func TestREPLStage4SlashCommands(t *testing.T) {
	var calls []string
	var out, errBuf bytes.Buffer
	client := Client{
		Out: &out,
		Err: &errBuf,
		Manage: func(_ context.Context, kind string, args []string, _ string, _ host.Executor, w io.Writer) error {
			calls = append(calls, kind+":"+strings.Join(args, " "))
			if kind == "webhook" {
				return errors.New("boom")
			}
			_, _ = io.WriteString(w, "ok-"+kind+"\n")
			return nil
		},
	}
	in := answers(t, "/schedule", "/pr watch https://github.com/a/b/pull/1", "/webhook list", "/quit")
	if err := client.repl(context.Background(), launch{dir: testProject}, in); err != nil {
		t.Fatalf("repl failed: %v", err)
	}
	want := []string{
		"schedule:list",
		"pr:watch https://github.com/a/b/pull/1",
		"webhook:list",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("Manage calls = %#v, want %#v", calls, want)
	}
	if !strings.Contains(out.String(), "ok-schedule") || !strings.Contains(errBuf.String(), "boom") {
		t.Fatalf("unexpected out=%q err=%q", out.String(), errBuf.String())
	}

	// Without Manage callback, commands fail gracefully.
	out.Reset()
	errBuf.Reset()
	client.Manage = nil
	if err := client.repl(context.Background(), launch{dir: testProject}, answers(t, "/schedule list", "/quit")); err != nil {
		t.Fatalf("repl nil manage: %v", err)
	}
	if !strings.Contains(errBuf.String(), "/schedule is unavailable") {
		t.Fatalf("expected unavailable message, got %q", errBuf.String())
	}
}
