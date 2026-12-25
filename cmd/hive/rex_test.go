package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRexCLI(t *testing.T) {
	var out bytes.Buffer
	if err := manageRex(nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hive rex config") || !strings.Contains(out.String(), "hive rex install") {
		t.Fatalf("unexpected help: %q", out.String())
	}

	out.Reset()
	if err := manageRex([]string{"config"}, &out); err != nil {
		t.Fatal(err)
	}
	lua := out.String()
	for _, want := range []string{
		`rex.set("resume.trust.hive"`,
		`command = { "hive", "--resume", rex.match.name }`,
		`rex.set("resume.trust.hive_idle"`,
		`HIVE_HOME = "keep"`,
		`name = "hive_resume"`,
		`name = "hive_split"`,
		`name = "hive_workspace"`,
		`name = "hive_worktree"`,
		`name = "hive_ask_pane"`,
		`rex.mode("hive"`,
	} {
		if !strings.Contains(lua, want) {
			t.Fatalf("config missing %q", want)
		}
	}

	if err := manageRex([]string{"config", "extra"}, &out); err == nil {
		t.Fatal("expected error for extra config arg")
	}
	if err := manageRex([]string{"bogus"}, &out); err == nil {
		t.Fatal("expected error for unknown subcommand")
	}

	dir := filepath.Join(t.TempDir(), "rex")
	// Dry run writes nothing.
	out.Reset()
	if err := manageRex([]string{"install", "--dir", dir, "--init", "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hive.lua")); !os.IsNotExist(err) {
		t.Fatal("dry-run should not write hive.lua")
	}

	// Install without --init writes hive.lua only.
	out.Reset()
	if err := manageRex([]string{"install", "--dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "hive.lua"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != rexHiveLua {
		t.Fatal("written hive.lua mismatch")
	}
	if _, err := os.Stat(filepath.Join(dir, "init.lua")); !os.IsNotExist(err) {
		t.Fatal("install without --init should not create init.lua")
	}

	// Install with --init creates init.lua and is idempotent.
	out.Reset()
	if err := manageRex([]string{"install", "--dir", dir, "--init"}, &out); err != nil {
		t.Fatal(err)
	}
	initData, err := os.ReadFile(filepath.Join(dir, "init.lua"))
	if err != nil {
		t.Fatal(err)
	}
	if string(initData) != "require(\"hive\")\n" {
		t.Fatalf("init.lua = %q", string(initData))
	}
	out.Reset()
	if err := manageRex([]string{"install", "--dir", dir, "--init"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already loads hive") {
		t.Fatalf("expected idempotent message, got %q", out.String())
	}

	// Respects XDG_CONFIG_HOME when --dir is omitted.
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	resolved, err := rexConfigDir("")
	if err != nil {
		t.Fatal(err)
	}
	if resolved != filepath.Join(xdg, "rex") {
		t.Fatalf("rexConfigDir = %q", resolved)
	}
}

func TestReloadEnvPreservesOSC7577TokenAndExecuteUnsetsIt(t *testing.T) {
	env := buildReloadEnv([]string{
		"PATH=/usr/bin",
		reloadGuardEnv + "=old",
		reloadNoticeEnv + "=0",
		osc7577TokenEnv + "=stale",
	}, "newhash", "fresh-token")
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, reloadGuardEnv+"=newhash") ||
		!strings.Contains(joined, reloadNoticeEnv+"=1") ||
		!strings.Contains(joined, osc7577TokenEnv+"=fresh-token") ||
		strings.Contains(joined, "stale") {
		t.Fatalf("unexpected reload env:\n%s", joined)
	}

	// Execute captures and strips OSC7577_TOKEN from process env.
	t.Setenv(osc7577TokenEnv, "secret-token-value-123456")
	var out, errOut bytes.Buffer
	code := execute([]string{"rex", "help"}, os.Stdin, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, err = %s", code, errOut.String())
	}
	if got := os.Getenv(osc7577TokenEnv); got != "" {
		t.Fatalf("expected OSC7577_TOKEN unset after execute, got %q", got)
	}
}
