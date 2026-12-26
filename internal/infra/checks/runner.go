// Package checks implements local hk/command discovery, rule persistence,
// Git working-tree snapshots, and process-group-isolated check execution.
package checks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/check"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/shell"
)

const (
	rulesFileName   = "checks.json"
	maxConfigBytes  = 1 << 20 // 1 MiB per candidate config file
	maxGitStdout    = 8 << 20 // 8 MiB
	maxGitStderr    = 8 << 10 // 8 KiB
	maxHKStdout     = 4 << 20 // 4 MiB
	maxStderrTail   = 16 << 10
	maxCommandTail  = 64 << 10
	deletedStamp    = "deleted"
	cancelWaitDelay = 2 * time.Second
)

var configCandidates = []string{
	"hk.local.pkl",
	".config/hk.local.pkl",
	"hk.pkl",
	".config/hk.pkl",
	"hk.toml",
	"hk.yaml",
	"hk.yml",
	"hk.json",
}

type ruleFile struct {
	Projects map[string]check.Rule `json:"projects,omitempty"`
}

// Runner implements post-turn check operations backed by the local filesystem,
// Git, and hk.
type Runner struct {
	Home string
}

func (r Runner) store() private.Store {
	return private.Store{Dir: filepath.Join(r.Home, "userdata")}
}

// Rule loads the check rule for project. A missing checks.json means undecided;
// an unreadable or invalid file returns an error.
func (r Runner) Rule(project string) (check.Rule, error) {
	var doc ruleFile
	err := r.store().Read(rulesFileName, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return check.Rule{}, nil
	}
	if err != nil {
		return check.Rule{}, err
	}
	if project == "" {
		return check.Rule{}, nil
	}
	return doc.Projects[filepath.Clean(project)], nil
}

// SetRule persists the check rule for project under an exclusive lock.
func (r Runner) SetRule(ctx context.Context, project string, rule check.Rule) error {
	if project == "" || !filepath.IsAbs(project) {
		return errors.New("project path must be absolute")
	}
	key := filepath.Clean(project)
	return r.store().Locked(ctx, rulesFileName, func(doc private.Document) error {
		var file ruleFile
		if err := doc.Read(&file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if file.Projects == nil {
			file.Projects = make(map[string]check.Rule)
		}
		if rule == (check.Rule{}) {
			delete(file.Projects, key)
		} else {
			file.Projects[key] = rule
		}
		return doc.Write(file)
	})
}

// Installed reports whether the hk binary is available on PATH.
func (r Runner) Installed() bool {
	_, err := exec.LookPath("hk")
	return err == nil
}

// Config discovers the nearest hk configuration file walking up from dir to
// the Git top level (inclusive). Non-Git directories return a zero Config.
// Digest hashes the name, length, and content of every existing candidate file
// at the selected level. Pkl configs can load other modules, so their digest
// also covers every .pkl file in the repository that Git does not ignore.
func (r Runner) Config(ctx context.Context, dir string) (check.Config, error) {
	top, ok, err := repoTop(ctx, dir)
	if err != nil || !ok {
		return check.Config{}, err
	}
	cur, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return check.Config{}, err
	}
	cur = filepath.Clean(cur)
	if !withinDir(top, cur) {
		return check.Config{}, nil
	}
	for {
		cfg, found, err := configAtLevel(cur)
		if err != nil {
			return check.Config{}, err
		}
		if found {
			if strings.HasSuffix(cfg.Path, ".pkl") {
				cfg.Digest, err = pklDigest(ctx, top, cfg.Digest)
			}
			return cfg, err
		}
		if cur == top {
			return check.Config{}, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return check.Config{}, nil
		}
		cur = parent
	}
}

func configAtLevel(dir string) (check.Config, bool, error) {
	var selected string
	h := sha256.New()
	for _, name := range configCandidates {
		full := filepath.Join(dir, filepath.FromSlash(name))
		info, err := os.Stat(full)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return check.Config{}, false, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := readCapped(full, maxConfigBytes)
		if err != nil {
			return check.Config{}, false, err
		}
		if selected == "" {
			selected = full
		}
		hashFile(h, name, data)
	}
	if selected == "" {
		return check.Config{}, false, nil
	}
	return check.Config{Path: selected, Digest: hex.EncodeToString(h.Sum(nil))}, true, nil
}

func pklDigest(ctx context.Context, top, base string) (string, error) {
	out, err := gitRun(ctx, top, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.pkl")
	if err != nil {
		return "", err
	}
	names := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	slices.Sort(names)
	h := sha256.New()
	h.Write([]byte(base))
	for _, name := range slices.Compact(names) {
		full := filepath.Join(top, filepath.FromSlash(name))
		info, err := os.Stat(full)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		}
		if err != nil {
			return "", err
		}
		data, err := readCapped(full, maxConfigBytes)
		if err != nil {
			return "", err
		}
		hashFile(h, name, data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashFile(h io.Writer, name string, data []byte) {
	fmt.Fprintf(h, "%s\x00%d\x00%s\x00", name, len(data), data)
}

func readCapped(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("hk config %s exceeds %d bytes", filepath.Base(path), maxBytes)
	}
	return data, nil
}

// Snapshot records HEAD and Lstat stamps for all modified or untracked files in
// the Git repository containing dir without mutating the index or objects.
func (r Runner) Snapshot(ctx context.Context, dir string) (check.Snapshot, error) {
	top, ok, err := repoTop(ctx, dir)
	if err != nil {
		return check.Snapshot{}, err
	}
	if !ok {
		return check.Snapshot{}, errors.New("not a git repository")
	}
	out, err := gitRun(ctx, top, "status", "--porcelain=v2", "--branch", "--untracked-files=all", "--no-renames", "-z")
	if err != nil {
		return check.Snapshot{}, err
	}
	snap := check.Snapshot{Dirty: map[string]string{}}
	records := bytes.Split(out, []byte{0})
	for i := 0; i < len(records); i++ {
		rec := string(records[i])
		if rec == "" {
			continue
		}
		switch {
		case strings.HasPrefix(rec, "# branch.oid "):
			oid := strings.TrimPrefix(rec, "# branch.oid ")
			if oid != "(initial)" {
				snap.Head = oid
			}
		case strings.HasPrefix(rec, "# "):
			continue
		case strings.HasPrefix(rec, "? "):
			rel := rec[2:]
			snap.Dirty[rel] = fileStamp(filepath.Join(top, filepath.FromSlash(rel)))
		case strings.HasPrefix(rec, "1 "):
			if rel, ok := nthSpaceRest(rec, 8); ok {
				snap.Dirty[rel] = fileStamp(filepath.Join(top, filepath.FromSlash(rel)))
			}
		case strings.HasPrefix(rec, "u "):
			if rel, ok := nthSpaceRest(rec, 10); ok {
				snap.Dirty[rel] = fileStamp(filepath.Join(top, filepath.FromSlash(rel)))
			}
		case strings.HasPrefix(rec, "2 "):
			if rel, ok := nthSpaceRest(rec, 9); ok {
				snap.Dirty[rel] = fileStamp(filepath.Join(top, filepath.FromSlash(rel)))
			}
			// Porcelain v2 -z follows rename/copy entries with the original path.
			i++
		}
	}
	return snap, nil
}

// Changed computes the real absolute paths of existing non-directory files
// touched between before and after (including commits when HEAD advanced) and
// reports whether anything at all changed (including pure deletions).
func (r Runner) Changed(ctx context.Context, dir string, before, after check.Snapshot) ([]string, bool, error) {
	top, ok, err := repoTop(ctx, dir)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, errors.New("not a git repository")
	}
	seen := map[string]struct{}{}
	touched := check.Touched(before, after)
	changed := len(touched) > 0
	for _, rel := range touched {
		seen[rel] = struct{}{}
	}
	if before.Head != "" && after.Head != "" && before.Head != after.Head {
		if !validOID(before.Head) || !validOID(after.Head) {
			return nil, false, errors.New("invalid git commit OID")
		}
		out, err := gitRun(ctx, top, "diff", "--name-only", "--no-renames", "-z", before.Head, after.Head, "--")
		if err != nil {
			return nil, false, err
		}
		for rec := range bytes.SplitSeq(out, []byte{0}) {
			if len(rec) == 0 {
				continue
			}
			changed = true
			seen[string(rec)] = struct{}{}
		}
	} else if before.Head == "" && after.Head != "" {
		if !validOID(after.Head) {
			return nil, false, errors.New("invalid git commit OID")
		}
		out, err := gitRun(ctx, top, "ls-tree", "-r", "--name-only", "-z", after.Head)
		if err != nil {
			return nil, false, err
		}
		for rec := range bytes.SplitSeq(out, []byte{0}) {
			if len(rec) == 0 {
				continue
			}
			changed = true
			seen[string(rec)] = struct{}{}
		}
	}
	rels := make([]string, 0, len(seen))
	for rel := range seen {
		rels = append(rels, rel)
	}
	slices.Sort(rels)
	var files []string
	for _, rel := range rels {
		abs := filepath.Join(top, filepath.FromSlash(rel))
		info, err := os.Lstat(abs)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if target, err := os.Stat(abs); err == nil && target.IsDir() {
				continue
			}
		}
		files = append(files, abs)
	}
	return files, changed, nil
}

// Run executes either a user-configured shell command or `hk check` in dir,
// isolating the child in its own process group so cancellation kills all
// descendants without hanging on inherited pipes.
func (r Runner) Run(ctx context.Context, dir string, rule check.Rule, cfg check.Config, files []string) check.Result {
	if rule.Command != "" {
		return redacted(runCommand(ctx, dir, rule.Command))
	}
	return redacted(runHK(ctx, dir, cfg, files))
}

// redacted removes credentials, because a result goes to an agent.
func redacted(res check.Result) check.Result {
	res.Reason = redact(res.Reason)
	for i, step := range res.Steps {
		res.Steps[i] = check.Step{Name: redact(step.Name), Output: redact(step.Output)}
	}
	return res
}

// redact cleans first, since a color code can separate a label from its value.
func redact(s string) string {
	s, _ = shell.RedactSecrets(shell.CleanText(s))
	return s
}

func runCommand(ctx context.Context, dir, command string) check.Result {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	// nil Stdin connects to os.DevNull.
	out := &tailBuffer{max: maxCommandTail}
	cmd.Stdout = out
	cmd.Stderr = out

	err := runGroup(ctx, cmd)
	if ctx.Err() != nil {
		return check.Result{Status: check.Unavailable, Reason: "cancelled"}
	}
	if err == nil {
		return check.Result{Status: check.Passed}
	}
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return check.Result{Status: check.Unavailable, Reason: err.Error()}
	}
	// The shell could not find (127) or execute (126) the command.
	if code := exit.ExitCode(); code == 126 || code == 127 {
		return check.Result{Status: check.Unavailable, Reason: lastNonEmptyLine(redact(string(out.buf)))}
	}
	return check.Result{
		Status: check.Failed,
		Steps:  []check.Step{{Name: command, Output: string(out.buf)}},
	}
}

func runHK(ctx context.Context, dir string, cfg check.Config, files []string) check.Result {
	cmd := exec.CommandContext(ctx, "hk", "check", "--check", "--stash", "none", "--format", "json", "--files0-from", "-")
	cmd.Dir = dir
	cmd.Env = replaceEnv(os.Environ(), "HK_FILE", cfg.Path)
	if len(files) > 0 {
		cmd.Stdin = strings.NewReader(strings.Join(files, "\x00"))
	} else {
		cmd.Stdin = bytes.NewReader(nil)
	}
	stdout := &limitBuffer{max: maxHKStdout}
	stderr := &tailBuffer{max: maxStderrTail}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := runGroup(ctx, cmd)
	if ctx.Err() != nil {
		return check.Result{Status: check.Unavailable, Reason: "cancelled"}
	}
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			return check.Result{Status: check.Unavailable, Reason: err.Error()}
		}
	}
	if stdout.overflow {
		return check.Result{Status: check.Unavailable, Reason: "hk output exceeded size limit"}
	}
	res, parseErr := check.ParseHK(stdout.buf.Bytes())
	if parseErr != nil {
		reason := lastNonEmptyLine(redact(string(stderr.buf)))
		if reason == "" {
			reason = parseErr.Error()
		}
		return check.Result{Status: check.Unavailable, Reason: reason}
	}
	return res
}

// runGroup asks for termination before killing. hk starts every step in its
// own process group and stops them only when it receives a signal it can
// handle, so killing hk outright would leave the steps running.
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
	if ctx.Err() != nil && cmd.Process != nil {
		_ = signal(syscall.SIGKILL)
	}
	// The command itself succeeded. Only a background process it left behind
	// still held the output open.
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

func replaceEnv(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, pair := range env {
		if !strings.HasPrefix(pair, prefix) {
			out = append(out, pair)
		}
	}
	return append(out, prefix+val)
}

func repoTop(ctx context.Context, dir string) (string, bool, error) {
	if dir == "" {
		return "", false, nil
	}
	out, err := gitRun(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		if strings.Contains(err.Error(), "not a git repository") {
			return "", false, nil
		}
		return "", false, err
	}
	top := strings.TrimSuffix(string(out), "\n")
	if top == "" {
		return "", false, nil
	}
	return filepath.Clean(top), true, nil
}

func gitRun(ctx context.Context, dir string, args ...string) ([]byte, error) {
	fullArgs := append([]string{
		"--no-pager",
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "color.ui=never",
	}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = dir
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "GIT_") && !strings.HasPrefix(pair, "HIVE_") {
			cmd.Env = append(cmd.Env, pair)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C")
	stdout := &boundedWriter{max: maxGitStdout}
	stderr := &tailBuffer{max: maxGitStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := runGroup(ctx, cmd); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("git %s: %w %s", args[0], err, lastNonEmptyLine(string(stderr.buf)))
	}
	return stdout.buf.Bytes(), nil
}

func withinDir(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func nthSpaceRest(s string, n int) (string, bool) {
	idx := 0
	for range n {
		sp := strings.IndexByte(s[idx:], ' ')
		if sp < 0 {
			return "", false
		}
		idx += sp + 1
	}
	return s[idx:], true
}

func fileStamp(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return deletedStamp
		}
		return "err:" + err.Error()
	}
	var ino uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ino = st.Ino
	}
	return fmt.Sprintf("%o:%d:%d:%d", info.Mode(), info.Size(), info.ModTime().UnixNano(), ino)
}

func validOID(oid string) bool {
	if len(oid) < 7 || len(oid) > 64 {
		return false
	}
	for i := range len(oid) {
		c := oid[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for _, line := range slices.Backward(lines) {
		if line := strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

type boundedWriter struct {
	buf bytes.Buffer
	max int
}

func (b *boundedWriter) Write(p []byte) (int, error) {
	if len(p) > b.max-b.buf.Len() {
		return 0, errors.New("git output too large")
	}
	return b.buf.Write(p)
}

type limitBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (l *limitBuffer) Write(p []byte) (int, error) {
	if l.overflow {
		return len(p), nil
	}
	rem := l.max - l.buf.Len()
	if len(p) > rem {
		l.buf.Write(p[:rem])
		l.overflow = true
		return len(p), nil
	}
	return l.buf.Write(p)
}

type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= t.max {
		t.buf = append(t.buf[:0], p[n-t.max:]...)
		return n, nil
	}
	if len(t.buf)+n > t.max {
		drop := len(t.buf) + n - t.max
		copy(t.buf, t.buf[drop:])
		t.buf = t.buf[:len(t.buf)-drop]
	}
	t.buf = append(t.buf, p...)
	return n, nil
}
