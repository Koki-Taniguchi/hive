package stdio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/provider"
)

// This helper runs only when invoked with one explicit mode. It never opens
// the network or calls a vendor program.
func TestProcessHelper(t *testing.T) {
	mode := os.Getenv("HIVE_TEST_HELPER")
	if mode == "" {
		return
	}
	if os.Getenv("HIVE_PRIVATE") != "" {
		os.Exit(93)
	}
	switch mode {
	case "plain", "plain-fail":
		fmt.Fprint(os.Stdout, "model-a  日本語\nmodel-b  Beta\n")
		if mode == "plain-fail" {
			os.Exit(9)
		}
	case "document", "document-fail":
		fmt.Fprint(os.Stdout, "{\n  \"result\": true\n}\n")
		if mode == "document-fail" {
			os.Exit(5)
		}
	case "agyWait":
		i := slices.Index(os.Args, "--app-data-dir")
		path := filepath.Join(os.Getenv("HOME"), ".gemini", os.Args[i+1], "log")
		if os.Mkdir(path, 0700) != nil || os.WriteFile(filepath.Join(path, "acp-server-test.log"), nil, 0600) != nil {
			os.Exit(96)
		}
		fallthrough
	case "wait":
		dir, _ := os.Getwd()
		fmt.Fprintf(os.Stdout, "{\"ready\":true,\"dir\":%q}\n", dir)
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "linger", "stuck":
		fmt.Println("{}")
		_, _ = io.Copy(io.Discard, os.Stdin)
		if mode == "stuck" {
			time.Sleep(time.Minute)
		}
		time.Sleep(300 * time.Millisecond)
		if os.WriteFile("left", nil, 0600) != nil {
			os.Exit(97)
		}
	case "exit":
		fmt.Fprintln(os.Stderr, "hidden-value")
		os.Exit(7)
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	default:
		os.Exit(99)
	}
	os.Exit(0)
}
func launch(t *testing.T, mode string) provider.Launch {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return provider.Launch{Binary: exe, Dir: t.TempDir(), Args: []string{"-test.run=^TestProcessHelper$"}, Env: []string{"HIVE_TEST_HELPER=" + mode, "GORACE=atexit_sleep_ms=0"}}
}
func TestProcess(t *testing.T) {
	t.Setenv("HIVE_PRIVATE", "hidden-value")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	p := Process{}
	err := p.Exchange(ctx, launch(t, "echo"), func(w provider.Wire) error {
		if err := w.Send(map[string]string{"text": "日本語\n; $HOME"}); err != nil {
			return err
		}
		var v map[string]string
		if err := w.Receive(&v); err != nil {
			return err
		}
		if v["text"] != "日本語\n; $HOME" {
			t.Fatal(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = p.Exchange(ctx, launch(t, "exit"), func(w provider.Wire) error { return w.Receive(new(any)) })
	if err == nil || strings.Contains(err.Error(), "hidden-value") || !strings.Contains(err.Error(), "exited before") {
		t.Fatal(err)
	}
	err = p.Exchange(ctx, launch(t, "wait"), func(w provider.Wire) error {
		var ready struct{ Ready bool }
		if err := w.Receive(&ready); err != nil || !ready.Ready {
			t.Fatal(err)
		}
		cancel()
		return w.Receive(new(any))
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	err = p.Exchange(ctx, launch(t, "wait"), func(w provider.Wire) error { t.Fatal("launched after cancellation"); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestCompletedTurnDoesNotWaitForExit(t *testing.T) {
	left := func(c provider.Launch) bool {
		_, err := os.Stat(filepath.Join(c.Dir, "left"))
		return err == nil
	}
	run := func(p Process, c provider.Launch, want error) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := p.Exchange(ctx, c, func(w provider.Wire) error {
			return errors.Join(w.Receive(new(any)), want)
		}); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	var exits sync.WaitGroup
	c := launch(t, "linger")
	run(Process{Exits: &exits}, c, nil)
	if left(c) {
		t.Fatal("waited for the exit")
	}
	if exits.Wait(); !left(c) {
		t.Fatal("killed during a clean shutdown")
	}
	c = launch(t, "linger")
	if run(Process{}, c, nil); !left(c) {
		t.Fatal("returned early without a tracker")
	}
	c = launch(t, "linger")
	if run(Process{Exits: &exits}, c, io.ErrClosedPipe); !left(c) {
		t.Fatal("a failed turn did not wait")
	}
	start := time.Now()
	run(Process{Exits: &exits}, launch(t, "stuck"), nil)
	if exits.Wait(); time.Since(start) < 2*time.Second {
		t.Fatal("no time to exit")
	}
}
func TestLines(t *testing.T) {
	var output bytes.Buffer
	l := NewLines(strings.NewReader("{\"v\":7}\r\nnull\nsecret-that-is-not-json\n"), &output)
	var v struct{ V int }
	if err := l.Receive(&v); err != nil || v.V != 7 {
		t.Fatal(v, err)
	}
	if err := l.Receive(&v); err != nil {
		t.Fatal(err)
	}
	if err := l.Receive(&v); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	if err := l.Receive(&v); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if err := l.Send("a\nb"); err != nil || output.String() != "\"a\\nb\"\n" {
		t.Fatal(err, output.String())
	}
	tooBig := NewLines(strings.NewReader(strings.Repeat("x", maxFrame+1)+"\n"), io.Discard)
	if err := tooBig.Receive(&v); err == nil {
		t.Fatal("unbounded frame")
	}
}

func TestSetupFailures(t *testing.T) {
	for _, cmd := range []*exec.Cmd{{Stdin: os.Stdin}, {Stdout: os.Stdout}} {
		in, out, err := openPipes(cmd)
		if err == nil || in != nil || out != nil {
			t.Fatal("leaked half-open pipes")
		}
	}
	err := (Process{}).Exchange(t.Context(), provider.Launch{Binary: filepath.Join(t.TempDir(), "absent")}, func(provider.Wire) error {
		t.Fatal("protocol started without process")
		return nil
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestEmptyWorkspace(t *testing.T) {
	p := Process{PrivateDir: t.TempDir()}
	c := launch(t, "wait")
	c.EmptyDir, c.Dir = true, ""
	for _, want := range []error{nil, io.ErrClosedPipe} {
		err := p.Exchange(t.Context(), c, func(w provider.Wire) error {
			var ready struct{ Dir string }
			if err := w.Receive(&ready); err != nil {
				return err
			}
			dir := w.(interface{ Dir() string }).Dir()
			if actual, err := filepath.EvalSymlinks(dir); err != nil || actual != ready.Dir || filepath.Dir(dir) != p.PrivateDir {
				t.Fatal(dir, ready.Dir, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatal(files, err)
			}
			if err := os.WriteFile(filepath.Join(dir, "written"), nil, 0600); err != nil {
				return err
			}
			return want
		})
		if !errors.Is(err, want) {
			t.Fatal(err)
		}
		if files, err := os.ReadDir(p.PrivateDir); err != nil || len(files) != 0 {
			t.Fatal(files, err)
		}
	}
	for _, dir := range []string{"relative", filepath.Join(p.PrivateDir, "absent")} {
		if err := (Process{PrivateDir: dir}).Exchange(t.Context(), c, func(provider.Wire) error {
			t.Fatal("ran without a private workspace")
			return nil
		}); err == nil {
			t.Fatal(dir)
		}
	}
}

func TestEmptyWorkspacePreservesPiModelChecks(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	c.EmptyDir, c.Dir = true, ""
	if got, err := piList(t, p, c); err != nil || !slices.Contains(got, "local/test/demo") {
		t.Fatal(got, err)
	}
	c.Args = []string{"--model", "local/test/demo"}
	err := p.Exchange(t.Context(), c, func(w provider.Wire) error {
		if dir := w.(interface{ Dir() string }).Dir(); filepath.Dir(dir) != p.PrivateDir {
			t.Fatal(dir)
		}
		if w.Send(map[string]any{"type": "prompt"}) == nil {
			t.Fatal("sent prompt before verifying the model")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	unchangedPi(t, p, base)
}

func TestSingleTextDocument(t *testing.T) {
	for _, mode := range []string{"plain", "plain-fail"} {
		cfg := launch(t, mode)
		cfg.SingleDocument = true
		var text provider.PlainText
		err := (Process{}).Exchange(t.Context(), cfg, func(w provider.Wire) error {
			return w.Receive(&text)
		})
		if (err == nil) != (mode == "plain") || text != "model-a  日本語\nmodel-b  Beta\n" {
			t.Fatal(mode, text, err)
		}
	}
	for _, raw := range []string{"\xff", strings.Repeat("a", maxFrame+1)} {
		text := provider.PlainText("unchanged")
		if (document{strings.NewReader(raw)}).Receive(&text) == nil || text != "unchanged" {
			t.Fatal("accepted invalid plain text")
		}
	}
}

func TestSingleJSON(t *testing.T) {
	for _, mode := range []string{"document", "document-fail", "exit"} {
		cfg := launch(t, mode)
		cfg.SingleDocument = true
		var result struct{ Result bool }
		err := (Process{}).Exchange(t.Context(), cfg, func(w provider.Wire) error {
			if w.Send(map[string]bool{}) == nil {
				t.Fatal("document accepted input")
			}
			return w.Receive(&result)
		})
		if (err == nil) != (mode == "document") || result.Result != (mode != "exit") {
			t.Fatal(mode, result, err)
		}
	}
	for _, v := range []string{"{}{}", "[]\n{}", strings.Repeat(" ", maxFrame-1) + "{}", "invalid"} {
		if (document{strings.NewReader(v)}).Receive(new(any)) == nil {
			t.Fatal("invalid document accepted")
		}
	}
	if err := (document{iotest.ErrReader(io.ErrClosedPipe)}).Receive(new(any)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
func TestUninstalledBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := (Process{}).Exchange(t.Context(), provider.Launch{Binary: "missing"}, func(provider.Wire) error { return nil })
	if !errors.Is(err, agent.ErrNotInstalled) {
		t.Fatal(err)
	}
}
