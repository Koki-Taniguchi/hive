package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
)

func TestReapAfterLosingMCPProcess(t *testing.T) {
	if os.Getenv("HIVE_TEST_LONG_BIND") == "1" {
		b := mcpdir.Binder{Home: os.Getenv("HIVE_HOME"), Executable: "/test/hive"}
		grant := agent.Grant{Run: "abrupt", Secret: "test-value"}
		set, release, err := b.Bind(t.Context(), agent.Request{Key: grant.Run, Grant: grant, Ephemeral: true}, "pi", []string{"HOME=" + os.Getenv("HOME")})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		fmt.Println(filepath.Dir(set.PiDir))
		io.Copy(io.Discard, os.Stdin)
		return
	}
	w := setup(t)
	isolate(t, w)
	t.Setenv("HIVE_NO_SERVER", "1")
	invoke(t, 0, "thread", "list")
	auth := filepath.Join(w.dir, ".pi", "agent", "auth.json")
	if err := os.MkdirAll(filepath.Dir(auth), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auth, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestReapAfterLosingMCPProcess$")
	cmd.Env = []string{"HIVE_TEST_LONG_BIND=1", "HIVE_HOME=" + os.Getenv("HIVE_HOME"), "HOME=" + w.dir, "GORACE=atexit_sleep_ms=0"}
	source, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	hold, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	lines := bufio.NewScanner(source)
	if !lines.Scan() {
		t.Fatal(lines.Err())
	}
	dir := lines.Text()
	if filepath.Dir(dir) != os.Getenv("HIVE_HOME") {
		t.Fatal(dir)
	}
	invoke(t, 0, "thread", "list")
	if _, grant, err := mcpdir.Read(dir); err != nil || grant.Run != "abrupt" {
		t.Fatal("cleared a live run", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("expected killed child")
	}
	if _, err := os.Stat(filepath.Join(dir, "pi", "mcp.json")); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "thread", "list")
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("orphan", err)
	}
	if v, err := os.ReadFile(auth); err != nil || string(v) != "unrelated" {
		t.Fatal("profile changed", err)
	}
}
