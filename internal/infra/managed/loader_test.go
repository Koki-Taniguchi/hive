package managedinfra

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/managed"
)

func TestLoadManagedPolicyFailClosed(t *testing.T) {
	home := t.TempDir()
	// No policy file -> inactive, no error.
	_, _, active, err := Load(home)
	if err != nil || active {
		t.Fatalf("expected inactive without file: active=%v err=%v", active, err)
	}

	// Valid policy in HIVE_HOME/managed-policy.json -> active.
	tmpl, _ := managed.RenderTemplate("strict")
	homePolicy := filepath.Join(home, "managed-policy.json")
	if err := os.WriteFile(homePolicy, []byte(tmpl), 0600); err != nil {
		t.Fatal(err)
	}
	pol, src, active, err := Load(home)
	if err != nil || !active || src != homePolicy || pol.WebhooksAllowed() {
		t.Fatalf("unexpected load result: pol=%+v src=%q active=%v err=%v", pol, src, active, err)
	}

	// Corrupt policy -> fails closed with error!
	if err := os.WriteFile(homePolicy, []byte(`{"version":1,"bad_key":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := Load(home); !errors.Is(err, managed.ErrInvalidPolicy) {
		t.Fatalf("expected ErrInvalidPolicy for corrupt file, got %v", err)
	}

	// Explicit HIVE_MANAGED_POLICY pointing to missing file -> fails closed!
	t.Setenv(EnvPolicyPath, filepath.Join(home, "missing.json"))
	if _, _, _, err := Load(home); err == nil {
		t.Fatal("expected fail-closed error when HIVE_MANAGED_POLICY is missing")
	}
}

// A link that leads nowhere means that the administrator's policy is lost, not
// that there is none.
func TestBrokenPolicyLinkFailsClosed(t *testing.T) {
	t.Setenv(EnvPolicyPath, "")
	home, gone := t.TempDir(), filepath.Join(t.TempDir(), "gone")
	path := filepath.Join(home, "managed-policy.json")
	if err := os.Symlink(gone, path); err != nil {
		t.Fatal(err)
	}
	if _, source, active, err := Load(home); err == nil || active || source != path {
		t.Fatalf("broken file link: source=%q active=%v err=%v", source, active, err)
	}
	linked := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(gone, linked); err != nil {
		t.Fatal(err)
	}
	if _, source, active, err := Load(linked); err == nil || active || source != filepath.Join(linked, "managed-policy.json") {
		t.Fatalf("broken folder link: source=%q active=%v err=%v", source, active, err)
	}
	if _, _, active, err := Load(filepath.Join(home, "missing")); err != nil || active {
		t.Fatalf("missing folder: active=%v err=%v", active, err)
	}
}
