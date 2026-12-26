package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestHelpOfEveryCommandWithOptions(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	for command, option := range map[string]string{
		"pair": "-ttl", "up": "-public-url", "doctor": "-json", "worktree prune": "-force",
		"auth token create": "-label", "environment link add": "-url",
		"service install": "-", "service protect": "-", "rex install": "-dry-run",
		"webhook list": "-project", "webhook add": "-secret", "webhook show": "-show-secret",
		"webhook deliveries": "-limit", "webhook test": "-payload", "webhook serve": "-listen",
		"schedule list": "-", "schedule add": "-cron", "schedule edit": "-cron",
		"pr list": "-", "pr watch": "-thread", "pr link": "-thread", "pr unlink": "-thread",
		"pr create": "-title", "pr comment": "-body", "pr merge": "-method",
		"workflow add": "-file", "workflow run": "-state", "workflow approve": "-answer",
		"providers acp add": "-command",
	} {
		for _, flag := range []string{"--help", "-h"} {
			out := invoke(t, 0, append(strings.Fields(command), flag)...)
			if !strings.HasPrefix(out, "usage: hive "+command) || !strings.Contains(out, "\n  "+option) {
				t.Errorf("%s %s:\n%s", command, flag, out)
			}
			for block := range strings.SplitSeq(out, "\n  -") {
				if _, text, ok := strings.Cut(block, "\n    \t"); ok && strings.TrimSpace(text) == "" {
					t.Errorf("%s has an option without a description: %s", command, block)
				}
			}
		}
	}
	if out := invoke(t, 0, "skills", "list", "--help"); out != skillsHelp {
		t.Error(out)
	}
	if text := invoke(t, 1, "pair", "--bogus"); !strings.Contains(text, "-bogus") {
		t.Error(text)
	}
}

func TestHelpPrintsUsageWithoutActing(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	for command, want := range map[string]string{
		"thread": "hive thread start", "thread start": "--branch", "thread rewind": "hive thread rewind", "git": "hive git status", "git diff": "--ignore-space",
		"queue": "hive queue list", "queue add": "--request-id", "memory": "hive memory auto", "memory list": "hive memory list", "usage": "--group-by",
		"exec": "hive exec", "exec resume": "hive exec", "resume": "hive resume", "fork": "hive fork", "-p": "--output-format",
		"providers": "--verbose", "providers --models": "--refresh", "providers acp list": "providers acp list", "providers acp remove": "<id>",
		"serve": "--idle-timeout", "worktree": "worktree prune", "status": "hive status", "version": "hive version", "upgrade": "--dry-run",
		"mcp": "hive mcp list", "mcp add": "hive mcp add", "mcp url": "hive mcp url", "import": "--recent", "import --provider pi": "--recent",
		"memory import --dry-run": "--no-llm", "skills enable demo": "hive skills", "rex config": "hive rex config",
		"service status": "service status", "service restart": "service restart", "service uninstall": "service uninstall",
		"policy check": "policy check", "policy show": "policy show", "policy settings": "policy settings", "policy templates": "policy templates",
		"auth pairing": "hive auth", "auth pairing list": "auth pairing list", "auth session revoke": "<id>", "auth token": "token create",
		"environment name": "hive environment", "environment link": "hive environment", "environment link revoke": "<id|name>",
		"schedule show": "<id>", "schedule pause": "<id>", "schedule resume": "<id>", "schedule run": "<id>", "schedule delete": "<id>",
		"webhook enable": "<id>", "webhook disable": "<id>", "webhook delete": "<id>",
		"pr unwatch": "<watch-id", "pr status": "<watch-id", "pr check": "<watch-id>",
		"workflow list": "workflow list", "workflow show": "<id>", "workflow delete": "<id>", "workflow runs": "workflow runs", "workflow status": "<run-id>",
		"workflow pause": "<run-id>", "workflow resume": "<run-id>", "workflow cancel": "<run-id>",
	} {
		for _, flag := range []string{"--help", "-h"} {
			t.Run(command+" "+flag, func(t *testing.T) {
				if out := invoke(t, 0, append(strings.Fields(command), flag)...); !strings.Contains(out, want) {
					t.Errorf("missing %q:\n%s", want, out)
				}
			})
		}
	}
	for _, line := range []string{"serve help", "import help", "worktree help", "thread help"} {
		t.Run(line, func(t *testing.T) { invoke(t, 0, strings.Fields(line)...) })
	}
	if out := invoke(t, 0, "environment", "name"); strings.Contains(out, "-h") {
		t.Error("help renamed the environment", out)
	}
	for command, want := range map[string]string{"--help": "hive version", "mcp --help": "hive mcp url"} {
		if out := invoke(t, 0, strings.Fields(command)...); !strings.Contains(out, want) {
			t.Errorf("%s does not list %s", command, want)
		}
	}
}

func TestExtraArgumentsAreRejectedBeforeActing(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	for _, line := range []string{
		"status extra", "status --bogus", "pair extra", "auth token create extra", "auth pairing list extra", "auth session list extra",
		"service status extra", "service status --bogus", "service install extra", "service protect extra", "service uninstall extra",
		"doctor extra", "version extra", "--version extra", "mcp url extra", "skills list extra", "skills check extra", "skills agents extra",
		"policy show extra", "policy settings extra", "policy check a b", "policy templates strict extra",
		"environment name --bogus", "environment link list extra", "environment link add --name n --url http://localhost --token t extra",
		"schedule list extra", "schedule add --name n --prompt p --interval 5m extra", "webhook list extra", "webhook add --name n --prompt p extra", "webhook deliveries id extra",
		"pr list extra", "pr create --title t extra", "pr link https://github.com/o/r/pull/1 --thread t extra", "schedule delete a b",
		"workflow list extra", "workflow runs id extra", "providers acp registry extra", "providers acp list extra", "providers acp add --from-registry goose extra",
	} {
		t.Run(line, func(t *testing.T) { invoke(t, 1, strings.Fields(line)...) })
	}
	e := endpoints{serve: func(context.Context, string, tx.Locker, host.Executor) error {
		t.Error("started a server")
		return nil
	}}
	if code := e.run(t.Context(), []string{"up", "--listen", "127.0.0.1:0", "extra"}, os.Stdin, io.Discard, io.Discard); code != 1 {
		t.Error("up", code)
	}
	for command, empty := range map[string]string{
		"auth pairing list": "No pairing codes.", "auth session list": "No sessions.", "environment link list": "No environment links.",
		"schedule list": "No scheduled tasks.", "webhook list": "No webhooks configured.", "pr list": "No PR watches", "providers acp list": "No generic ACP agents",
	} {
		if out := invoke(t, 0, strings.Fields(command)...); !strings.Contains(out, empty) {
			t.Errorf("%s: %s", command, out)
		}
	}
	if _, err := os.Stat(filepath.Join(w.dir, "Library")); !os.IsNotExist(err) {
		t.Error("installed a service", err)
	}
}

func TestPruneStopsWithoutTheListOfRunningThreads(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := manageWorktrees(context.Background(), file, []string{"prune"}, &out); err == nil || out.Len() != 0 {
		t.Fatal(err, out.String())
	}
}
