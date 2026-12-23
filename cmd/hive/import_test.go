package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/native"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func importEnv(t *testing.T) workspace {
	t.Helper()
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	for _, k := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		t.Setenv(k, "")
	}
	return w
}
func writeLog(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func codexLog(w workspace, id string) string {
	return fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q,"id":%q}}
{"type":"event_msg","payload":{"type":"user_message","message":"/clear"}}
{"type":"event_msg","timestamp":%q,"payload":{"type":"agent_message","message":"echo hold-abc"}}
`, w.dir, id, time.Now().Add(-time.Hour).UTC().Truncate(time.Hour).Format(time.RFC3339))
}

func TestImportLocalCLIAndResume(t *testing.T) {
	w := importEnv(t)
	dir := filepath.Join(w.dir, ".codex", "sessions", "2026", "01", "01")
	src := filepath.Join(dir, "file.jsonl")
	raw := codexLog(w, "native-test")
	writeLog(t, src, raw)
	writeLog(t, filepath.Join(dir, "bad.jsonl"), "bad")
	if !strings.Contains(invoke(t, 0, "import", "--help"), "--recent") {
		t.Fatal("help")
	}
	args := []string{"import", "--provider", "codex"}
	importArgs := func(exit int, values ...string) string { return invoke(t, exit, append(args, values...)...) }
	var preview native.Preview
	list := importArgs(0, "--list", "--json")
	if json.Unmarshal([]byte(list), &preview) != nil || len(preview.Entries) != 1 || preview.Skipped != 1 || strings.Contains(list, "native-test") {
		t.Fatal(list)
	}
	id := preview.Entries[0].ID
	if got := importArgs(0); !strings.Contains(got, id) || !strings.Contains(got, "/clear") || !strings.Contains(got, "2 msgs") {
		t.Fatal(got)
	}
	importArgs(1, id, "missing")
	importArgs(1, "--recent")
	if _, err := os.Stat(os.Getenv("HIVE_HOME")); !os.IsNotExist(err) {
		t.Fatal("created hive db during preview", err)
	}
	if got := importArgs(0, id); !strings.Contains(got, "added 2") || !strings.Contains(got, "--resume "+id) {
		t.Fatal(got)
	}
	if got := importArgs(0, "--json", id); !strings.Contains(got, `"added":0`) {
		t.Fatal(got)
	}
	reply := invoke(t, 0, "--resume", id, "-p", "continue-abc", "--json")
	var out usecase.Outcome
	if json.Unmarshal([]byte(reply), &out) != nil || out.Turn.At.Thread != id || out.Turn.Reply.Text != "echo continue-abc" || out.Turn.Reply.Session != "" {
		t.Fatal(reply)
	}
	if b, err := os.ReadFile(src); err != nil || string(b) != raw {
		t.Fatal("source changed", err)
	}
	more := raw + `{"type":"event_msg","payload":{"type":"user_message","message":"delta"}}` + "\n"
	writeLog(t, src, more)
	if got := importArgs(1, id); !strings.Contains(got, "--fork-session") {
		t.Fatal(got)
	}
	if got := importArgs(0, "--file", src, "--fork-session", "--json"); !strings.Contains(got, `"added":3`) || strings.Contains(got, `"thread":"`+id+`"`) {
		t.Fatal(got)
	}
	for _, v := range []string{"native-test", "delta"} {
		if strings.Contains(invoke(t, 0, "thread", "show", id), v) {
			t.Fatal(v)
		}
	}
}

func TestImportOtherCLIFormats(t *testing.T) {
	w := importEnv(t)
	for _, tc := range []struct{ provider, key, sub, raw string }{
		{"claude", "CLAUDE_CONFIG_DIR", "projects", `{"type":"user","sessionId":"cc","cwd":%q,"message":{"role":"user","content":"hello"}}`},
		{"pi", "PI_CODING_AGENT_SESSION_DIR", "", `{"type":"session","version":3,"id":"pi","cwd":%q}
{"type":"message","id":"a","parentId":null,"message":{"role":"user","content":"hello"}}`},
	} {
		root := t.TempDir()
		t.Setenv(tc.key, root)
		path := filepath.Join(root, tc.sub, "cwd", "session.jsonl")
		writeLog(t, path, fmt.Sprintf(tc.raw, w.dir))
		if got := invoke(t, 0, "import", "--provider", tc.provider); !strings.Contains(got, "unknown time") || !strings.Contains(got, "hello") {
			t.Fatal(got)
		}
		invoke(t, 1, "import", "--provider", tc.provider, "--file", path, "--project", t.TempDir())
		invoke(t, 0, "import", "--provider", tc.provider, "--file", path)
	}
	if got := invoke(t, 0, "thread", "list", "--json"); strings.Count(got, `"id":"import-`) != 2 {
		t.Fatal(got)
	}
}

func TestBatchImportAndValidation(t *testing.T) {
	w := importEnv(t)
	if err := os.Mkdir(".git", 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(w.dir, ".codex", "sessions")
	for i := range 3 {
		tag := fmt.Sprint(i)
		writeLog(t, filepath.Join(root, tag+".jsonl"), codexLog(w, tag))
	}
	if got := invoke(t, 0, "import", "--provider", "codex", "--list"); !strings.Contains(got, "recent") {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "import", "--provider", "codex", "--recent", "--json"); strings.Count(got, `"added":2`) != 3 {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "import", "--provider", "codex", "--recent", "--json"); strings.Count(got, `"added":0`) != 3 {
		t.Fatal(got)
	}
	many := make([]native.Entry, 101)
	for i := range many {
		many[i].Recent = true
	}
	if _, err := selectEntries(terminal.ImportOptions{Recent: true}, many); err == nil {
		t.Fatal("over limit")
	}
	invoke(t, 1, "import")
	invoke(t, 1, "import", "--provider", "agy")
	invoke(t, 1, "import", "--provider", "codex", "--file", "x.jsonl")
	t.Setenv("CODEX_HOME", "relative")
	invoke(t, 1, "import", "--provider", "codex")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HIVE_HOME", "bad")
	invoke(t, 1, "import", "--provider", "codex", "--recent")
	t.Setenv("HIVE_HOME", filepath.Join(root, "0.jsonl"))
	invoke(t, 1, "import", "--provider", "codex", "--recent")
}
