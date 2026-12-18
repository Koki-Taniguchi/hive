package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type comparisonJSON struct {
	Key, Base string
	Members   []struct {
		Key, Provider, Model, Error string
		Outcome                     usecase.Outcome
	}
}

func TestConcurrentComparisonInRealWorktrees(t *testing.T) {
	w := setup(t)
	project := gitProject(t, w)
	for _, name := range []string{"pi", "claude", "agy"} {
		if err := os.Symlink(filepath.Join(w.bin, "codex"), filepath.Join(w.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	args := []string{"thread", "start", "--request-id", "design", "--base", "main", "--provider", "codex", "--provider", "claude/fast", "--provider", "agy", "--provider", "pi", "--json", project, "hold-comparison"}
	client := w.startClient(t, ctx, args...)
	dirs := make([]string, 4)
	for i := range dirs {
		dirs[i] = filepath.Join(w.dir, "store", "worktrees", fmt.Sprintf("design-%d", i+1))
		for {
			if _, e := os.Stat(filepath.Join(dirs[i], "hold-comparison")); e == nil {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("not all CLIs ran concurrently", dirs[i])
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	// Nothing has returned before all four agents have started in separate directories.
	for i, d := range dirs {
		if err := os.WriteFile(filepath.Join(d, "tracked"), []byte(fmt.Sprintf("variant %d\n", i)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.cmd.Wait(); err != nil {
		t.Fatal(err, client.logs.String(), client.out.String())
	}
	var v comparisonJSON
	if err := json.Unmarshal(client.out.Bytes(), &v); err != nil || len(v.Members) != 4 || v.Key != "design" || len(v.Base) != 64 {
		t.Fatal(err, client.out.String())
	}
	for i, m := range v.Members {
		turn := m.Outcome.Turn
		if m.Provider != []string{"codex", "claude", "agy", "pi"}[i] || m.Model != []string{"Default", "fast", "Default", "Default"}[i] || m.Error != "" || turn.Status != domain.Completed || turn.Key != m.Key || turn.At.Directory != dirs[i] || turn.Prompt != "hold-comparison" || turn.Reply.Session != "" || turn.Before.Head != v.Base || turn.After.Head != v.Base || turn.Before.Tree == turn.After.Tree {
			t.Fatal(i, m)
		}
		if out := w.run(t, "", 0, "git", "diff", "--source", "turn", m.Key, m.Key); !strings.Contains(out, fmt.Sprintf("+variant %d", i)) {
			t.Fatal(m.Key, out)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(project, "tracked")); err != nil || string(raw) != "before\n" {
		t.Fatal(string(raw), err)
	}
	git := exec.CommandContext(ctx, "git", "-C", project, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-m", "move main")
	if out, e := git.CombinedOutput(); e != nil {
		t.Fatal(string(out), e)
	}
	raw := w.run(t, "", 0, args...)
	var replay comparisonJSON
	if err := json.Unmarshal([]byte(raw), &replay); err != nil || replay.Base != v.Base || len(replay.Members) != 4 {
		t.Fatal(err, raw)
	}
	for _, m := range replay.Members {
		if !m.Outcome.Replayed {
			t.Fatal(m)
		}
	}
	args[len(args)-1] = "changed"
	w.run(t, "", 1, args...)
}

func TestMultiModelPrintAndPreflight(t *testing.T) {
	w := setup(t)
	p := gitProject(t, w)
	w.run(t, "", 1, "-p", "-C", p, "--provider", "codex", "--provider", "claude", "bad")
	if s := w.run(t, "", 0, "thread", "list", "--json"); strings.TrimSpace(s) != "[]" {
		t.Fatal(s)
	}
	text := w.run(t, "read me", 0, "-p", "-C", p, "--provider", "codex/faster", "--provider", "codex/deeper", "-")
	if strings.Count(text, "echo read me") != 2 || strings.Index(text, "codex/faster") < 0 || strings.Index(text, "codex/deeper") < strings.Index(text, "codex/faster") {
		t.Fatal(text)
	}
}
