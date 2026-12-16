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
	"strings"
	"testing"
	"time"

	"hive/internal/provider"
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
	case "wait":
		fmt.Fprintln(os.Stdout, `{"ready":true}`)
		_, _ = io.Copy(io.Discard, os.Stdin)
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
