package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestPrivateSettingsWithEveryCLI(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Setenv("HIVE_NO_SERVER", "1")
	t.Chdir(w.dir)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HIVE_HOME")
	file := filepath.Join(home, "userdata", "settings.json")
	if _, err := readSettings(home); err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, cli := range []string{"pi", "codex", "claude", "agy"} {
		if cli != "codex" {
			if err := os.Symlink(filepath.Join(w.bin, "hive"), filepath.Join(w.bin, cli)); err != nil {
				t.Fatal(err)
			}
		}
		write(fmt.Sprintf(`{"defaults":{"instructions":"general"},"projects":{%q:{"instructions":"shared-%s"}}}`, dir, cli))
		raw := invoke(t, 0, "--provider", cli, "-p", "--json", "ask")
		var o usecase.Outcome
		if json.Unmarshal([]byte(raw), &o) != nil || o.Turn.Status != domain.Completed || !o.Turn.UserInstructions || !o.Turn.ProjectInstructions || !strings.Contains(o.Turn.Reply.Text, "general") || !strings.Contains(o.Turn.Reply.Text, "shared-"+cli) || o.Turn.Prompt != "ask" {
			t.Fatal(cli, raw)
		}
	}
	write(fmt.Sprintf(`{"defaults":{"provider":"pi"},"projects":{%q:{"provider":"claude","providers":{"claude":{"model":"sonnet","permission_mode":"acceptEdits"},"agy":{"enabled":false}}}}}`, dir))
	for _, want := range []struct {
		args            []string
		provider, model string
		mode            policy.Permission
	}{
		{[]string{"-p", "--json", "ask"}, "claude", "sonnet", policy.AcceptEdits},
		{[]string{"thread", "start", "--json", "ask"}, "claude", "sonnet", policy.AcceptEdits},
		{[]string{"thread", "start", "--json", "--scratch", "ask"}, "pi", "", ""},
		{[]string{"-p", "--json", "--permission-mode", "default", "ask"}, "claude", "sonnet", ""},
		{[]string{"-p", "--json", "--provider", "codex", "--model", "m", "ask"}, "codex", "m", ""},
	} {
		var o usecase.Outcome
		raw := invoke(t, 0, want.args...)
		if json.Unmarshal([]byte(raw), &o) != nil || o.Turn.Status != domain.Completed {
			t.Fatal(raw)
		}
		a := o.Turn.At
		if a.Target.Provider != want.provider || a.Target.Model != want.model || a.Permission != want.mode {
			t.Fatal(want, a)
		}
	}
	if logs := invoke(t, 1, "-p", "--provider", "antigravity", "ask"); !strings.Contains(logs, "disabled") {
		t.Fatal(logs)
	}
	for _, bad := range []string{`{"defaults":{"instructions":"not leaked"},"unknown":true}`, `{"projects":{"relative":{}}}`} {
		write(bad)
		if _, err := readSettings(home); !errors.Is(err, domain.ErrSettings) {
			t.Fatal(err)
		}
		s := invoke(t, 0, "-p", "--json", "ask")
		if !strings.Contains(s, `"settings_warning":true`) || strings.Contains(s, "not leaked") {
			t.Fatal(s)
		}
	}
	write(`{"defaults":{"instructions":"hidden"}}`)
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readSettings(home); !errors.Is(err, domain.ErrSettings) {
		t.Fatal(err)
	}
}

func TestSaveTeamRolePersistence(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()
	// Pre-populate another user preference to ensure it is preserved.
	dir := filepath.Join(home, "userdata")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaults":{"instructions":"keep me"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	spec := domain.MemberSpec{Provider: "agy", Model: "gemini-4-neon-xhigh", Effort: policy.EffortXHigh}
	if err := saveTeamRole(ctx, home, "coding", &spec); err != nil {
		t.Fatal(err)
	}
	got, err := readSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.Defaults.Instructions != "keep me" {
		t.Fatalf("lost existing preference: %+v", got)
	}
	if r := got.Defaults.Team.Roles["coding"]; r.Primary != spec {
		t.Fatalf("saved role = %+v, want %+v", r, spec)
	}
	// Invalid member spec must fail validation without corrupting file.
	bad := domain.MemberSpec{Provider: "unknown"}
	if err := saveTeamRole(ctx, home, "coding", &bad); !errors.Is(err, domain.ErrSettings) {
		t.Fatalf("expected ErrSettings, got %v", err)
	}
	// Delete single role, then reset all.
	if err := saveTeamRole(ctx, home, "coding", nil); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamRole(ctx, home, "writer", &spec); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamRole(ctx, home, "", nil); err != nil {
		t.Fatal(err)
	}
	got, err = readSettings(home)
	if err != nil || len(got.Defaults.Team.Roles) != 0 || got.Defaults.Instructions != "keep me" {
		t.Fatalf("after reset = %+v, err=%v", got, err)
	}
}

func TestLanguageWaitsForAnOlderServer(t *testing.T) {
	answer := func(reply error) host.Executor {
		return adminHost(func(_ context.Context, q host.Request) (host.Response, error) {
			if q.Op != host.Translate || q.Value == nil || *q.Value != "" {
				t.Error("sent reasoning while checking the server")
			}
			return host.Response{}, reply
		})
	}
	unsafe := errors.New("unsafe hive socket")
	old := errors.New("unknown operation")
	for _, tc := range []struct {
		name   string
		server host.Executor
		err    error
		ok     bool
	}{
		{"no server", nil, nil, true},
		{"stale socket", answer(syscall.ECONNREFUSED), nil, true},
		{"current server", answer(usecase.ErrTranslateBlank), nil, true},
		{"older server", answer(old), nil, false},
		{"unsafe socket", nil, unsafe, false},
		{"missing token", nil, os.ErrNotExist, false},
	} {
		err := checkLanguageServer(t.Context(), "/home", func(string) (host.Executor, error) { return tc.server, tc.err })
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestSaveLanguagePersistence(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()
	dir := filepath.Join(home, "userdata")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	initial := `{"defaults":{"instructions":"keep me","provider":"claude"},"projects":{"/repo":{"language":"en","provider":"codex"}}}`
	file := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(file, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveLanguage(ctx, home, "ja"); err != nil {
		t.Fatal(err)
	}
	got, err := readSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.Defaults.Language != "ja" || got.Defaults.Instructions != "keep me" || got.Defaults.Provider != "claude" || got.Projects["/repo"].Language != "en" || got.Projects["/repo"].Provider != "codex" {
		t.Fatalf("unexpected settings after save: %+v", got)
	}
	// Unknown language must fail without modifying existing settings.
	if err := saveLanguage(ctx, home, "jp"); !errors.Is(err, domain.ErrSettings) {
		t.Fatalf("expected ErrSettings, got %v", err)
	}
	got, err = readSettings(home)
	if err != nil || got.Defaults.Language != "ja" {
		t.Fatalf("settings changed after rejected save: %+v, err=%v", got, err)
	}
	// "none" clears Defaults.Language while keeping everything else intact.
	if err := saveLanguage(ctx, home, "none"); err != nil {
		t.Fatal(err)
	}
	got, err = readSettings(home)
	if err != nil || got.Defaults.Language != "" || got.Defaults.Instructions != "keep me" || got.Projects["/repo"].Language != "en" {
		t.Fatalf("after none = %+v, err=%v", got, err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"defaults":{"instructions":"keep me","provider":"claude","language"`) {
		t.Fatalf("expected Defaults.Language to be omitted, got %s", raw)
	}
}
