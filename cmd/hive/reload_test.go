package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

func TestBinaryWatcherDetectsUpdateAndPreventsLoop(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "hive")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho v1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	h1, err := fileSHA256(bin)
	if err != nil {
		t.Fatal(err)
	}
	w := &binaryWatcher{launchPath: bin, startHash: h1}
	if _, _, ok := w.Updated(); ok {
		t.Fatal("unchanged binary reported as updated")
	}

	// Replace binary with updated content.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho v2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	gotPath, gotHash, ok := w.Updated()
	if !ok || gotPath != bin || gotHash == h1 {
		t.Fatalf("Updated = (%q, %q, %v), want updated", gotPath, gotHash, ok)
	}

	// Loop guard prevents re-execing into the same hash.
	t.Setenv(reloadGuardEnv, gotHash)
	if _, _, ok := w.Updated(); ok {
		t.Fatal("loop guard failed to suppress reload")
	}
}

func TestBuildReloadArgsPreservesSessionState(t *testing.T) {
	got := buildReloadArgs("/opt/homebrew/bin/hive", terminal.ReloadState{
		Dir:       "/work/hive",
		ThreadID:  "abc123",
		Provider:  "claude",
		Model:     "opus",
		Effort:    policy.EffortHigh,
		Orch:      false,
		Dangerous: true,
	})
	want := []string{
		"/opt/homebrew/bin/hive",
		"-C", "/work/hive",
		"--no-orch",
		"--provider", "claude",
		"--model", "opus",
		"--effort", "high",
		"--dangerous",
		"--resume", "abc123",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %v, want %v", got, want)
	}

	gotOrch := buildReloadArgs("hive", terminal.ReloadState{
		Dir:  "/work/hive",
		Orch: true,
		Plan: true,
	})
	wantOrch := []string{"hive", "-C", "/work/hive", "--orch", "--permission-mode", "plan"}
	if !slices.Equal(gotOrch, wantOrch) {
		t.Fatalf("orch args = %v, want %v", gotOrch, wantOrch)
	}
}
