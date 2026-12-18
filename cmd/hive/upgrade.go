package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/updater"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
	"github.com/Koki-Taniguchi/hive/internal/upgrade"
)

const upgradeHelp = `hive upgrade [--dry-run] [--json] [claude codex agy pi ...]
  指定なしで4つの CLI を順番に更新。hive 本体は対象外です。
  --dry-run   更新コマンドの確認のみ。外部プログラムは起動しません。
  --json      結果の配列を標準出力に書きます。
  未導入・導入元不明・使用中の CLI は見送り、残りの更新を続けます。
`

func describe(p upgrade.Plan) string {
	return terminal.Safe(filepath.Base(p.Program) + " " + strings.Join(p.Args, " "))
}

func upgradeCLI(ctx context.Context, args []string, out, stderr io.Writer) int {
	flags := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, upgradeHelp) }
	dry := flags.Bool("dry-run", false, "")
	machine := flags.Bool("json", false, "")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "hive upgrade:", terminal.Safe(err.Error()))
		return 1
	}
	names, err := upgrade.Targets(flags.Args())
	if err != nil {
		return fail(err)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	// Resolve on the invoking machine. Updating software is never an RPC.
	local := updater.Local{Home: userHome, PiDir: os.Getenv("PI_CODING_AGENT_DIR"), Output: stderr}
	s := upgrade.Service{Inspect: local, Run: local}
	if !*dry {
		dir, err := home()
		if err != nil {
			return fail(err)
		}
		db, err := journal.Open(dir)
		if err != nil {
			return fail(err)
		}
		defer db.Close()
		s.Locks = db
	}
	results, err := s.Apply(ctx, names, *dry, func(p upgrade.Plan) {
		fmt.Fprintf(stderr, "[%s] %s\n", p.Provider, describe(p))
	})
	status := 0
	if *machine {
		if encErr := json.NewEncoder(out).Encode(results); encErr != nil {
			return fail(encErr)
		}
	}
	for _, r := range results {
		detail := r.Reason
		switch r.State {
		case upgrade.Planned:
			detail = describe(r.Plan)
		case upgrade.OK:
			detail = "更新コマンドが完了しました"
		default:
			status = 1
		}
		if !*machine {
			fmt.Fprintf(out, "%-7s  %-11s  %s\n", r.Provider, r.State, terminal.Safe(detail))
		}
	}
	if ctx.Err() != nil {
		return 130
	}
	if err != nil {
		return fail(err)
	}
	return status
}
