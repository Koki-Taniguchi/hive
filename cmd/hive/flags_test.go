package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
