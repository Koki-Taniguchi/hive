package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/guardian"
)

// The fake planner runs in a child process. Record only its workspace so the
// test can verify both the number of calls and cleanup after each one.
func fakePlannerWorkspace(dir string) bool {
	home := os.Getenv("HOME")
	cwd, err := os.Getwd()
	if err != nil || cwd != dir || filepath.Dir(dir) != filepath.Join(home, "store") {
		return false
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		return false
	}
	f, err := os.OpenFile(filepath.Join(home, "planner-calls"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return false
	}
	_, err = f.WriteString(dir + "\n")
	return f.Close() == nil && err == nil
}

func fakeGoalDraft(text string) string {
	switch {
	case strings.Contains(text, "Switch to a JSON parser instead"):
		return "GOAL: Parse JSON records\nREASON: The requested format changed to JSON.\nEVIDENCE: Switch to a JSON parser instead"
	case strings.Contains(text, "Build an XML exporter instead"):
		return "GOAL: Export XML records\nREASON: The user now needs XML output.\nEVIDENCE: Build an XML exporter instead"
	case strings.Contains(text, "Build a CSV parser"):
		return "GOAL: Parse CSV records"
	default:
		return "KEEP"
	}
}

func TestInteractiveAutomaticGoal(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Setenv("HIVE_NO_SERVER", "1")
	t.Setenv("HIVE_MANAGED_POLICY", "")
	t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")
	t.Setenv("HIVE_LIMITS_AUTO_REFRESH", "0")
	project := t.TempDir()
	repl := func(script string, args ...string) (string, string) {
		t.Helper()
		in, err := os.CreateTemp(t.TempDir(), "stdin")
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		if _, err := in.WriteString(script + "/exit\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out, logs strings.Builder
		args = append([]string{"-C", project, "--no-orch", "--no-memory"}, args...)
		if code := (endpoints{interactive: true}).run(t.Context(), args, in, &out, &logs); code != 0 {
			t.Fatal(code, out.String(), logs.String())
		}
		return out.String(), logs.String()
	}
	// The first draft inherits the orchestrator. Once explicitly pinned,
	// the planner must continue using that target even when the lead changes.
	out, logs := repl(`/team set orchestrator codex/planner-test low
Build a CSV parser
/team set planner codex/planner-test low
/team set orchestrator codex/other-model low
Switch to a JSON parser instead
/goal set Parse CSV records
Switch to a JSON parser instead
/goal reject
/goal status
Build an XML exporter instead
/goal accept
/compact --boundary
`)
	for _, notice := range []string{"Automatic goal · Parse CSV records", "Automatic goal · Parse JSON records", "Proposed goal · Parse JSON records", "Proposed goal · Export XML records", "Reason · The user now needs XML output."} {
		if !strings.Contains(logs, notice) {
			t.Fatalf("missing %q\n%s\n%s", notice, out, logs)
		}
	}
	for _, line := range []string{"Goal proposal rejected.", "Goal · Parse CSV records", "Goal accepted · Export XML records", "Next turn will compact 4 prior turns"} {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q\n%s\n%s", line, out, logs)
		}
	}

	// Reopen the journal. The accepted goal must reach the next main model
	// even after compaction. Clearing it leaves only the user's prompt.
	out, logs = repl("Check the output format\n", "--continue")
	if !strings.Contains(out, "Goal · Export XML records") ||
		!strings.Contains(out, guardian.WrapUntrusted("Export XML records")+"\n\nCheck the output format") {
		t.Fatal(out, logs)
	}
	path := filepath.Join(w.dir, "planner-calls")
	calls, err := os.ReadFile(path)
	dirs := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if err != nil || len(dirs) != 5 {
		t.Fatal("expected one planner call per turn until /goal clear", dirs, err, out, logs)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("planner workspace was not removed", dir, err)
		}
	}
	out, logs = repl("/goal clear\nCheck the fixtures\n", "--continue")
	if !strings.Contains(out, "Goal cleared.") || !strings.Contains(out, "echo Check the fixtures") {
		t.Fatal(out, logs)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(calls) {
		t.Fatal("planner ran after /goal clear", err, out, logs)
	}
}
