// Command hive runs a local client or a persistent multi-session host.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"hive/internal/host"
	"hive/internal/infra/ipc"
	"hive/internal/infra/journal"
	"hive/internal/infra/stdio"
	"hive/internal/provider"
	"hive/internal/terminal"
	"hive/internal/usecase"
)

func main() {
	os.Exit(execute(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func execute(args []string, in *os.File, out, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return run(ctx, args, in, out, stderr)
}
func home() (string, error) {
	if path := os.Getenv("HIVE_HOME"); path != "" {
		if !filepath.IsAbs(path) {
			return "", errors.New("HIVE_HOME must be absolute")
		}
		return filepath.Clean(path), nil
	}
	path, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(path, ".hive"), nil
}

func terminalFile(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func run(ctx context.Context, args []string, in *os.File, out, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, "hive:", terminal.Safe(err.Error()))
		return 1
	}
	serve := false
	if len(args) > 0 {
		switch args[0] {
		case "help", "--help", "-h":
			fmt.Fprint(out, terminal.Help)
			return 0
		case "version", "--version":
			fmt.Fprintln(out, "hive 0.1.0-dev")
			return 0
		case "upgrade":
			return upgradeCLI(ctx, args[1:], out, stderr)
		case "update":
			return fail(errors.New("CLI の一括更新には hive upgrade を使ってください。hive 本体の更新は未実装です"))
		case "providers":
			for _, name := range []string{"codex", "claude", "agy", "pi"} {
				path, err := exec.LookPath(name)
				if err != nil {
					path = "未検出"
				}
				fmt.Fprintf(out, "%-8s %s\n", name, terminal.Safe(path))
			}
			return 0
		case "serve":
			if len(args) != 1 {
				return fail(errors.New("usage: hive serve"))
			}
			serve = true
		}
	}
	dir, err := home()
	if err != nil {
		return fail(err)
	}
	db, err := journal.Open(dir)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	ui := terminal.Client{In: in, Out: out, Err: stderr, Interactive: terminalFile(in)}
	if !serve {
		server, err := ipc.Connect(dir)
		if err != nil {
			return fail(err)
		}
		if server != nil {
			ui.API = server
			return ui.Run(ctx, args)
		}
	}
	service := &usecase.Service{
		Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Outbox: db, Sessions: db, Memories: db,
		Agents: provider.New(stdio.Process{}, os.Environ()), Now: time.Now,
	}
	if err := service.Recover(ctx); err != nil {
		return fail(err)
	}
	local := host.New(service)
	if serve {
		if err := ipc.Serve(ctx, dir, db, local); err != nil {
			return fail(err)
		}
		return 0
	}
	ui.API = local
	return ui.Run(ctx, args)
}
