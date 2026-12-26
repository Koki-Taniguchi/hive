package checks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/check"
)

func initRepo(t *testing.T, withCommit bool) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.name", "Tester")
	runGit(t, dir, "config", "user.email", "tester@example.com")
	if withCommit {
		writeFile(t, filepath.Join(dir, "base.txt"), "base\n")
		writeFile(t, filepath.Join(dir, "pre.txt"), "pre\n")
		writeFile(t, filepath.Join(dir, "del.txt"), "del\n")
		runGit(t, dir, "add", ".")
		runGit(t, dir, "commit", "-q", "-m", "init")
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestRuleStorePersistenceAndInvalidFile(t *testing.T) {
	home := t.TempDir()
	r := Runner{Home: home}
	ctx := t.Context()

	// Missing file means undecided.
	rule, err := r.Rule("/proj/a")
	if err != nil || rule != (check.Rule{}) {
		t.Fatalf("missing file: rule=%+v err=%v", rule, err)
	}

	// Store hk rule and custom command for different projects.
	if err := r.SetRule(ctx, "/proj/a", check.Rule{Digest: "deadbeef"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetRule(ctx, "/proj/b", check.Rule{Command: "make vet"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetRule(ctx, "/proj/c", check.Rule{Off: true}); err != nil {
		t.Fatal(err)
	}

	gotA, err := r.Rule("/proj/a")
	if err != nil || gotA != (check.Rule{Digest: "deadbeef"}) {
		t.Fatalf("gotA=%+v err=%v", gotA, err)
	}
	gotB, err := r.Rule("/proj/b")
	if err != nil || gotB != (check.Rule{Command: "make vet"}) {
		t.Fatalf("gotB=%+v err=%v", gotB, err)
	}
	gotC, err := r.Rule("/proj/c")
	if err != nil || gotC != (check.Rule{Off: true}) {
		t.Fatalf("gotC=%+v err=%v", gotC, err)
	}

	// Corrupt checks.json must return an error.
	if err := os.WriteFile(filepath.Join(home, "userdata", "checks.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Rule("/proj/a"); err == nil {
		t.Fatal("expected error for invalid checks.json")
	}
}

func TestConfigDiscoveryOrderDigestAndBoundary(t *testing.T) {
	r := Runner{Home: t.TempDir()}
	ctx := t.Context()

	// Non-git directory returns empty Config without error.
	nonGit := t.TempDir()
	writeFile(t, filepath.Join(nonGit, "hk.pkl"), "x")
	cfg, err := r.Config(ctx, nonGit)
	if err != nil || cfg != (check.Config{}) {
		t.Fatalf("non-git: cfg=%+v err=%v", cfg, err)
	}

	// Config outside repo root must not be discovered.
	outer := t.TempDir()
	writeFile(t, filepath.Join(outer, "hk.pkl"), "outer")
	repo := filepath.Join(outer, "repo")
	if err := os.MkdirAll(repo, 0755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	cfg, err = r.Config(ctx, repo)
	if err != nil || cfg != (check.Config{}) {
		t.Fatalf("must not escape repo root: cfg=%+v err=%v", cfg, err)
	}

	// Subdirectory walks up to repo root; hk.local.pkl wins over hk.pkl,
	// and modifying hk.pkl changes the combined digest.
	realRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(realRepo, "a", "b")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(realRepo, "hk.pkl"), "shared-v1")
	writeFile(t, filepath.Join(realRepo, "hk.local.pkl"), "local-v1")

	cfg1, err := r.Config(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(realRepo, "hk.local.pkl")
	if cfg1.Path != wantPath || cfg1.Digest == "" {
		t.Fatalf("cfg1=%+v want path=%q", cfg1, wantPath)
	}

	writeFile(t, filepath.Join(realRepo, "hk.pkl"), "shared-v2")
	cfg2, err := r.Config(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Path != wantPath || cfg2.Digest == cfg1.Digest {
		t.Fatalf("changing shared hk.pkl must change digest: %+v vs %+v", cfg1, cfg2)
	}

	// Oversized config (>1 MiB) fails closed.
	writeFile(t, filepath.Join(realRepo, "hk.json"), strings.Repeat("x", maxConfigBytes+1))
	if _, err := r.Config(ctx, sub); err == nil {
		t.Fatal("expected error for oversized config file")
	}
}

func TestSnapshotAndChangedScenarios(t *testing.T) {
	r := Runner{Home: t.TempDir()}
	ctx := t.Context()

	t.Run("committed untracked deleted pre-dirty subdirectory spaces newlines", func(t *testing.T) {
		repo := initRepo(t, true)
		sub := filepath.Join(repo, "sub", "dir")
		if err := os.MkdirAll(sub, 0755); err != nil {
			t.Fatal(err)
		}
		// Pre-dirty file left untouched across the turn.
		writeFile(t, filepath.Join(repo, "pre.txt"), "dirty before\n")

		before, err := r.Snapshot(ctx, sub)
		if err != nil || before.Head == "" {
			t.Fatalf("before=%+v err=%v", before, err)
		}

		// Commit a change, add untracked files with spaces and newlines, delete del.txt.
		writeFile(t, filepath.Join(repo, "base.txt"), "committed change\n")
		runGit(t, repo, "add", "base.txt")
		runGit(t, repo, "commit", "-q", "-m", "update base")

		spaceFile := filepath.Join(repo, "with space.txt")
		newlineFile := filepath.Join(repo, "line1\nline2.txt")
		writeFile(t, spaceFile, "sp\n")
		writeFile(t, newlineFile, "nl\n")
		if err := os.Remove(filepath.Join(repo, "del.txt")); err != nil {
			t.Fatal(err)
		}

		after, err := r.Snapshot(ctx, sub)
		if err != nil {
			t.Fatal(err)
		}
		files, changed, err := r.Changed(ctx, sub, before, after)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatal("expected changed=true")
		}
		want := []string{
			filepath.Join(repo, "base.txt"),
			newlineFile,
			spaceFile,
		}
		slices.Sort(want)
		if !slices.Equal(files, want) {
			t.Fatalf("files = %q, want %q", files, want)
		}
	})

	t.Run("deletion only counts as changed with no paths", func(t *testing.T) {
		repo := initRepo(t, true)
		before, err := r.Snapshot(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(repo, "del.txt")); err != nil {
			t.Fatal(err)
		}
		after, err := r.Snapshot(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		files, changed, err := r.Changed(ctx, repo, before, after)
		if err != nil {
			t.Fatal(err)
		}
		if !changed || len(files) != 0 {
			t.Fatalf("files=%v changed=%v", files, changed)
		}
	})

	t.Run("unborn HEAD untracked and initial commit", func(t *testing.T) {
		repo := initRepo(t, false)
		before, err := r.Snapshot(ctx, repo)
		if err != nil || before.Head != "" {
			t.Fatalf("unborn before=%+v err=%v", before, err)
		}

		// Untracked file on unborn HEAD.
		u := filepath.Join(repo, "new.txt")
		writeFile(t, u, "hello\n")
		mid, err := r.Snapshot(ctx, repo)
		if err != nil || mid.Head != "" {
			t.Fatalf("mid=%+v err=%v", mid, err)
		}
		files, changed, err := r.Changed(ctx, repo, before, mid)
		if err != nil || !changed || !slices.Equal(files, []string{u}) {
			t.Fatalf("unborn untracked: files=%v changed=%v err=%v", files, changed, err)
		}

		// Initial commit on unborn HEAD.
		runGit(t, repo, "add", "new.txt")
		runGit(t, repo, "commit", "-q", "-m", "initial")
		after, err := r.Snapshot(ctx, repo)
		if err != nil || after.Head == "" {
			t.Fatalf("after=%+v err=%v", after, err)
		}
		files, changed, err = r.Changed(ctx, repo, before, after)
		if err != nil || !changed || !slices.Equal(files, []string{u}) {
			t.Fatalf("unborn initial commit: files=%v changed=%v err=%v", files, changed, err)
		}
	})
}

func TestRunFakeHKAndCustomCommand(t *testing.T) {
	r := Runner{Home: t.TempDir()}
	ctx := t.Context()
	work := t.TempDir()

	// Create fake hk on PATH.
	binDir := t.TempDir()
	fakeHK := filepath.Join(binDir, "hk")
	script := `#!/bin/sh
mode="${FAKE_HK_MODE:-pass}"
if [ -n "$FAKE_HK_CAPTURE" ]; then
  printf 'ARGS=%s\nHK_FILE=%s\n' "$*" "$HK_FILE" > "$FAKE_HK_CAPTURE"
  cat > "${FAKE_HK_CAPTURE}.stdin"
fi
case "$mode" in
  pass)
    printf '{"schema_version":1,"kind":"run_result","hook":"check","status":"passed","steps":[{"name":"lint","status":"passed"}]}\n'
    exit 0
    ;;
  fail)
    printf '{"schema_version":1,"kind":"run_result","hook":"check","status":"failed","steps":[{"name":"lint","status":"failed","output":"bad line"}]}\n'
    exit 1
    ;;
  badflag)
    printf 'error: unexpected argument --files0-from\n' >&2
    exit 2
    ;;
  configerr)
    printf '{"schema_version":1,"kind":"run_result","hook":"check","status":"failed","failure":"missing check hook","steps":[]}\n'
    exit 1
    ;;
esac
`
	if err := os.WriteFile(fakeHK, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HK_FILE", "/should/be/overridden")

	if !r.Installed() {
		t.Fatal("expected Installed() to be true")
	}

	capture := filepath.Join(work, "cap")
	t.Setenv("FAKE_HK_CAPTURE", capture)
	cfg := check.Config{Path: filepath.Join(work, "hk.pkl"), Digest: "d1"}
	files := []string{filepath.Join(work, "a b.txt"), filepath.Join(work, "c\nd.txt")}

	// Pass: verify args, HK_FILE override, and NUL-separated stdin.
	t.Setenv("FAKE_HK_MODE", "pass")
	res := r.Run(ctx, work, check.Rule{Digest: "d1"}, cfg, files)
	if res.Status != check.Passed {
		t.Fatalf("pass res=%+v", res)
	}
	meta, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(meta), "ARGS=check --check --stash none --format json --files0-from -") {
		t.Fatalf("unexpected args: %q", meta)
	}
	if !strings.Contains(string(meta), "HK_FILE="+cfg.Path+"\n") {
		t.Fatalf("HK_FILE not overridden: %q", meta)
	}
	stdinBytes, err := os.ReadFile(capture + ".stdin")
	if err != nil {
		t.Fatal(err)
	}
	if string(stdinBytes) != strings.Join(files, "\x00") {
		t.Fatalf("stdin=%q want %q", stdinBytes, strings.Join(files, "\x00"))
	}

	// Failure with step output.
	t.Setenv("FAKE_HK_MODE", "fail")
	res = r.Run(ctx, work, check.Rule{Digest: "d1"}, cfg, files)
	if res.Status != check.Failed || len(res.Steps) != 1 || res.Steps[0].Name != "lint" || res.Steps[0].Output != "bad line" {
		t.Fatalf("fail res=%+v", res)
	}

	// Non-JSON output -> unavailable with last stderr line.
	t.Setenv("FAKE_HK_MODE", "badflag")
	res = r.Run(ctx, work, check.Rule{Digest: "d1"}, cfg, files)
	if res.Status != check.Unavailable || !strings.Contains(res.Reason, "--files0-from") {
		t.Fatalf("badflag res=%+v", res)
	}

	// Config error -> unavailable.
	t.Setenv("FAKE_HK_MODE", "configerr")
	res = r.Run(ctx, work, check.Rule{Digest: "d1"}, cfg, files)
	if res.Status != check.Unavailable || res.Reason != "missing check hook" {
		t.Fatalf("configerr res=%+v", res)
	}

	// Custom command pass & fail (verifies stdin is /dev/null and combined tail output).
	res = r.Run(ctx, work, check.Rule{Command: "test ! -t 0 && ! read x"}, check.Config{}, nil)
	if res.Status != check.Passed {
		t.Fatalf("custom pass res=%+v", res)
	}
	res = r.Run(ctx, work, check.Rule{Command: "echo out; echo err >&2; exit 3"}, check.Config{}, nil)
	if res.Status != check.Failed || len(res.Steps) != 1 || !strings.Contains(res.Steps[0].Output, "out") || !strings.Contains(res.Steps[0].Output, "err") {
		t.Fatalf("custom fail res=%+v", res)
	}
}

func TestMissingCommandIsUnavailable(t *testing.T) {
	work := t.TempDir()
	writeFile(t, filepath.Join(work, "plain.txt"), "x")
	for _, command := range []string{"hive-no-such-command", "./plain.txt"} {
		res := Runner{}.Run(t.Context(), work, check.Rule{Command: command}, check.Config{}, nil)
		if res.Status != check.Unavailable || !strings.Contains(res.Reason, strings.TrimPrefix(command, "./")) {
			t.Fatalf("%s: res=%+v", command, res)
		}
	}
}

// A Pkl config can load other modules, so changing one of them must be as
// visible as changing the config itself.
func TestConfigDigestCoversPklModules(t *testing.T) {
	r, repo := Runner{}, initRepo(t, true)
	writeFile(t, filepath.Join(repo, "app", "hk.pkl"), `amends "../ci/steps.pkl"`)
	writeFile(t, filepath.Join(repo, "ci", "steps.pkl"), "one")
	writeFile(t, filepath.Join(repo, "ci", "gone.pkl"), "gone")
	runGit(t, repo, "add", ".")
	if err := os.Remove(filepath.Join(repo, "ci", "gone.pkl")); err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		t.Helper()
		cfg, err := r.Config(t.Context(), filepath.Join(repo, "app"))
		if err != nil || cfg.Path != filepath.Join(repo, "app", "hk.pkl") {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
		return cfg.Digest
	}
	first := digest()
	writeFile(t, filepath.Join(repo, "notes.txt"), "unrelated")
	if digest() != first {
		t.Fatal("unrelated file changed the digest")
	}
	writeFile(t, filepath.Join(repo, "ci", "steps.pkl"), "two")
	second := digest()
	writeFile(t, filepath.Join(repo, "ci", "new.pkl"), "untracked")
	if second == first || digest() == second {
		t.Fatal("a changed or new module must change the digest")
	}
}

func TestGitFailureIsNotAMissingRepository(t *testing.T) {
	repo := initRepo(t, true)
	t.Setenv("PATH", t.TempDir())
	_, err := Runner{}.Snapshot(t.Context(), repo)
	if err == nil || strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("err=%v", err)
	}
}

func TestCommandLeavingBackgroundProcessPasses(t *testing.T) {
	res := Runner{}.Run(t.Context(), t.TempDir(), check.Rule{Command: "sleep 5 & exit 0"}, check.Config{}, nil)
	if res.Status != check.Passed {
		t.Fatalf("res=%+v", res)
	}
}

// hk runs each step in a separate process group, out of reach of a group
// kill, and stops them only when it can handle the signal.
func TestCancellationLetsHKStopItsSteps(t *testing.T) {
	bin, work := t.TempDir(), t.TempDir()
	script := `#!/bin/bash
set -m
sleep 60 &
step=$!
trap 'kill -KILL -- -$step; exit 1' TERM
echo $step > step.pid.tmp && mv step.pid.tmp step.pid
wait
`
	if err := os.WriteFile(filepath.Join(bin, "hk"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan check.Result, 1)
	go func() { done <- Runner{}.Run(ctx, work, check.Rule{Digest: "d"}, check.Config{Path: "hk.pkl"}, nil) }()
	pid := 0
	for deadline := time.Now().Add(5 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if raw, err := os.ReadFile(filepath.Join(work, "step.pid")); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
	}
	if pid == 0 {
		t.Fatal("step did not start")
	}
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		t.Fatalf("step must own its process group: %d %v", group, err)
	}
	cancel()
	if res := <-done; res.Status != check.Unavailable {
		t.Fatalf("res=%+v", res)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("step survived cancellation")
}

func TestCancellationKillsGrandchildren(t *testing.T) {
	r := Runner{Home: t.TempDir()}
	work := t.TempDir()
	pidFile := filepath.Join(work, "grandchild.pid")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// The grandchild ignores SIGTERM and holds stdout/stderr open.
	cmdStr := `trap "" TERM; sleep 60 & echo $! > "` + pidFile + `"; wait`
	done := make(chan check.Result, 1)
	go func() {
		done <- r.Run(ctx, work, check.Rule{Command: cmdStr}, check.Config{}, nil)
	}()

	// Wait until grandchild PID file is written.
	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
				pid = n
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("grandchild did not start")
	}

	cancel()
	select {
	case res := <-done:
		if res.Status != check.Unavailable || res.Reason != "cancelled" {
			t.Fatalf("unexpected result after cancel: %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run hung after cancellation")
	}

	// Confirm the grandchild process is gone.
	checkDead := time.Now().Add(3 * time.Second)
	for time.Now().Before(checkDead) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("grandchild pid %d survived cancellation", pid)
}

func TestFailedOutputIsRedacted(t *testing.T) {
	const value = "demo-only-123456"
	work, bin := t.TempDir(), t.TempDir()
	run := func(rule check.Rule) check.Result {
		return Runner{}.Run(t.Context(), work, rule, check.Config{Path: "hk.pkl"}, nil)
	}
	fake := func(body string) {
		if err := os.WriteFile(filepath.Join(bin, "hk"), []byte("#!/bin/sh\n"+body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	got := map[string]check.Result{
		"command": run(check.Rule{Command: "printf 'lint\\naccess_\\033[0mtoken=" + value + "\\n' >&2; exit 1"}),
		"missing": run(check.Rule{Command: "echo access_token=" + value + " >&2; exit 127"}),
	}
	fake(`echo '{"schema_version":1,"kind":"run_result","status":"failed","failure":"access_token=` + value + `","steps":[{"name":"lint","status":"failed","output":"access_token=` + value + `"}]}'; exit 1`)
	got["hk"] = run(check.Rule{Digest: "d"})
	fake("echo access_token=" + value + " >&2; exit 1")
	got["hk error"] = run(check.Rule{Digest: "d"})
	for name, res := range got {
		if text := fmt.Sprint(res) + res.Prompt("check", 1); strings.Contains(text, value) || !strings.Contains(text, "[REDACTED]") {
			t.Errorf("%s: %q", name, text)
		}
	}
}
