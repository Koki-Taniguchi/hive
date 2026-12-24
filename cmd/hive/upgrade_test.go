package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/upgrade"
)

func fakeUpgrade() int {
	home := os.Getenv("HOME")
	cwd, _ := os.Getwd()
	if cwd != home || os.Getenv("HIVE_TEST_SECRET") != "" || os.Getenv("PI_SELF_UPDATE_COMMAND") != "" {
		return 50
	}
	name := filepath.Base(os.Args[0])
	f, err := os.OpenFile(filepath.Join(home, "actions"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 51
	}
	defer f.Close()
	if _, err = f.WriteString(name + " " + strings.Join(os.Args[1:], " ") + "\n"); err != nil {
		return 52
	}
	if _, err := os.Stat(filepath.Join(home, "fail-"+name)); err == nil {
		return 53
	}
	return 0
}

func upgradeEnv(t *testing.T) workspace {
	t.Helper()
	w := setup(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel string, b []byte) string {
		name := filepath.Join(w.dir, rel)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, b, 0700); err != nil {
			t.Fatal(err)
		}
		return name
	}
	link := func(target, rel string) {
		if err := os.Symlink(target, filepath.Join(w.dir, rel)); err != nil {
			t.Fatal(err)
		}
	}
	// Fixture paths mimic the four installation types on the development Mac.
	write(".local/bin/agy", bin)
	link(write(".local/share/claude/versions/1.0.0", bin), ".local/bin/claude")
	link(write(".pi/agent/bin/pi", bin), ".local/bin/pi")
	write(".pi/agent/install/current-version", []byte("1.0.0\n"))
	link(write(".local/Caskroom/codex/1.0.0/bin/codex", bin), ".local/bin/codex")
	link(exe, ".local/bin/brew")
	link(exe, ".local/bin/hive")
	w.bin = filepath.Join(w.dir, ".local", "bin")
	return w
}

func actions(t *testing.T, w workspace) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, "actions"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}
func results(t *testing.T, raw string, want ...upgrade.State) {
	t.Helper()
	var got []upgrade.Result
	if json.Unmarshal([]byte(raw), &got) != nil || len(got) != len(want) {
		t.Fatal(raw)
	}
	for i, v := range want {
		if got[i].State != v {
			t.Fatal(i, raw)
		}
	}
}
func TestUpgradeBatch(t *testing.T) {
	w := upgradeEnv(t)
	results(t, w.run(t, "", 0, "upgrade", "--dry-run", "--json"), upgrade.Planned, upgrade.Planned, upgrade.Planned, upgrade.Planned)
	if _, err := os.Stat(filepath.Join(w.dir, "store")); !os.IsNotExist(err) {
		t.Fatal("dry-run opened the journal")
	}
	w.run(t, "", 1, "upgrade", "claude", "something-else")
	if got := actions(t, w); got != "" {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "fail-brew"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	results(t, w.run(t, "", 1, "upgrade", "--json"), upgrade.OK, upgrade.Failed, upgrade.OK, upgrade.OK)
	want := "claude update\nbrew upgrade --cask codex\nagy update\npi update --self --no-approve\n"
	if got := actions(t, w); got != want {
		t.Fatal(got)
	}
	results(t, w.run(t, "", 0, "upgrade", "--json", "antigravity", "agy"), upgrade.OK)
	if got := actions(t, w); got != want+"agy update\n" {
		t.Fatal(got)
	}
}
func TestUpgradeLeasesAcrossProcesses(t *testing.T) {
	w := upgradeEnv(t)
	db, err := journal.Open(filepath.Join(w.dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hold := func() func() {
		end, ok, err := db.TryUseProvider(t.Context(), "claude")
		if err != nil || !ok {
			t.Fatal(err)
		}
		t.Cleanup(end)
		return end
	}
	a, b := hold(), hold()
	// Turns that are running never stop an update.
	raw := w.run(t, "", 0, "upgrade", "--json", "claude", "pi")
	results(t, raw, upgrade.OK, upgrade.OK)
	if strings.Count(raw, "running turns keep the old version") != 1 {
		t.Fatal(raw)
	}
	if raw := w.run(t, "", 0, "upgrade", "claude"); !strings.Contains(raw, "completed (in use by hive; running turns keep the old version)") {
		t.Fatal(raw)
	}
	a()
	b()
	raw = w.run(t, "", 0, "upgrade", "--json", "claude")
	results(t, raw, upgrade.OK)
	if strings.Contains(raw, "in use") {
		t.Fatal(raw)
	}
	want := "claude update\npi update --self --no-approve\nclaude update\nclaude update\n"
	if got := actions(t, w); got != want {
		t.Fatal(got)
	}
	// Only another updater of the same CLI does.
	finish, ok, err := db.TryInstall(t.Context(), "claude")
	if !ok || err != nil {
		t.Fatal(err)
	}
	defer finish()
	results(t, w.run(t, "", 1, "upgrade", "--json", "claude", "pi"), upgrade.Busy, upgrade.OK)
	if got := actions(t, w); got != want+"pi update --self --no-approve\n" {
		t.Fatal(got)
	}
	end, ok, err := db.TryUpgrade(context.Background(), "codex")
	if !ok || err != nil {
		t.Fatal(err)
	}
	defer end()
	// The reverse direction must also be blocked before admission.
	w.run(t, "", 1, "thread", "start", "--provider", "codex", "hi")
	if got := w.run(t, "", 0, "thread", "list", "--json"); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
}
func TestUpgradeMissingAndUnknown(t *testing.T) {
	w := setup(t)
	results(t, w.run(t, "", 1, "upgrade", "--json", "codex", "claude"), upgrade.Unsupported, upgrade.Missing)
	if got := actions(t, w); got != "" {
		t.Fatal(got)
	}
}
