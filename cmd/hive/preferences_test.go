package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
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
	if logs := invoke(t, 1, "-p", "--provider", "antigravity", "ask"); !strings.Contains(logs, "無効") {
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
