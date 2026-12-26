package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/host"
	memimportinfra "github.com/Koki-Taniguchi/hive/internal/infra/memimport"
)

const memoryImportHelp = `Usage: hive memory import [options]

Import and fact-check folder-scoped memories & session preferences from
Claude Code, Codex, Antigravity (agy), and Pi into hive project memory.

Options:
  --project DIR       Target project folder (default: current directory)
  --provider LIST     Sources to scan: all, claude, codex, agy, pi (repeatable or comma-separated)
  --dry-run           Preview candidates and local workspace checks without saving
  --no-llm            Skip Layer-2 LLM code fact-checking (save locally verified notes only)
  --verifier NAME     Optional CLI provider to run LLM fact-checking (claude|codex|agy|pi)
  --model NAME        Optional model override for the LLM fact-checker
  --json              Output machine-readable JSON summary
`

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func manageMemoryImport(ctx context.Context, args []string, exec host.Executor, out io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		_, err := io.WriteString(out, memoryImportHelp)
		return err
	}
	fs := flag.NewFlagSet("memory import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var project, verifier, model string
	var dryRun, noLLM, asJSON bool
	var providers stringSliceFlag
	fs.StringVar(&project, "project", "", "target project directory")
	fs.Var(&providers, "provider", "source CLIs to scan")
	fs.BoolVar(&dryRun, "dry-run", false, "preview without saving")
	fs.BoolVar(&noLLM, "no-llm", false, "skip LLM verification")
	fs.StringVar(&verifier, "verifier", "", "LLM verifier provider")
	fs.StringVar(&model, "model", "", "LLM verifier model")
	fs.BoolVar(&asJSON, "json", false, "JSON output")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(out, memoryImportHelp)
		return err
	} else if err != nil {
		return fmt.Errorf("%w (run hive memory import --help)", err)
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments (run hive memory import --help)")
	}
	resolved, err := (localProjects{}).Resolve(project)
	if err != nil {
		return err
	}
	opts := memimportinfra.Options{
		Project:   resolved,
		Providers: providers,
		DryRun:    dryRun,
		NoLLM:     noLLM,
		JSON:      asJSON,
		Provider:  verifier,
		Model:     model,
	}
	_, err = memimportinfra.Run(ctx, opts, exec, out)
	return err
}
