package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/models"
)

func TestProviderFeaturesDoNotRequireLoginOrLaunch(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	var got []installedCLI
	if err := json.Unmarshal([]byte(invoke(t, 0, "providers", "--json")), &got); err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	for i, r := range got {
		if r.Name != []string{"codex", "claude", "agy", "pi"}[i] || r.Installed != (i == 0) || r.Installed != (r.Path != "") || r.Capabilities.Plan != (i < 2) || len(r.Permissions) != []int{4, 4, 3, 2}[i] {
			t.Fatal(r)
		}
	}
	out := invoke(t, 0, "providers", "--verbose")
	for label, count := range map[string]int{"temporary": 4, "permissions": 4, "questions": 2, "/plan": 2, "/steer": 2, "/usage --refresh": 3, "/model --refresh": 4, "acceptEdits": 1, "workspace-write": 1, "not found": 3} {
		if strings.Count(out, label) != count {
			t.Fatal(out)
		}
	}
	invoke(t, 1, "providers", "--verbose", "--json")
	invoke(t, 1, "providers", "--bad")
}
func TestModelMenuAcrossSeparateInvocations(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	settings := filepath.Join(w.dir, "store", "userdata")
	if err := os.MkdirAll(settings, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settings, "settings.json"), []byte(`{"defaults":{"providers":{"codex":{"models":{"remote-option":"自分の名前","extra":"Extra"}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	query := func(args ...string) models.Catalog {
		t.Helper()
		text := invoke(t, 0, append([]string{"providers", "--models", "--json"}, args...)...)
		var v models.Catalog
		if err := json.Unmarshal([]byte(text), &v); err != nil || len(v.Options) == 0 || v.Options[0].ID != "Default" {
			t.Fatal(text, err)
		}
		return v
	}
	if v := query(); v.Source != "bundled" || v.Refresh != "" || v.Provider != "codex" {
		t.Fatal(v)
	}
	fresh := query("--provider", "codex", "--refresh")
	if fresh.Source != "cache" || fresh.Refresh != "updated" || fresh.At.IsZero() || len(fresh.Options) != 3 || !reflect.DeepEqual(fresh.Options[1], models.Option{ID: "remote-option", Label: "自分の名前"}) || fresh.Options[2].ID != "extra" {
		t.Fatal(fresh)
	}
	if err := os.Remove(filepath.Join(w.bin, "codex")); err != nil {
		t.Fatal(err)
	}
	if v := query(); v.Refresh != "" || !v.At.Equal(fresh.At) || len(v.Options) != 3 {
		t.Fatal(v)
	}
	if v := query("--refresh"); v.Refresh != "not_installed" || !v.At.Equal(fresh.At) {
		t.Fatal(v)
	}
	t.Setenv("CODEX_HOME", filepath.Join(w.dir, "alternate"))
	if v := query(); v.Source != "bundled" || !v.At.IsZero() {
		t.Fatal(v)
	}
	if v := query("--provider", "claude"); v.Source != "bundled" || v.Provider != "claude" {
		t.Fatal(v)
	}
	journal, err := os.ReadFile(filepath.Join(w.dir, "store", "transactions.jsonl"))
	if err != nil && !os.IsNotExist(err) || len(journal) != 0 {
		t.Fatal("created conversation", len(journal), err)
	}
}
