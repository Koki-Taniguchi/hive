package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestCodexReceivesOnlyTheSelectedLines(t *testing.T) {
	w := setup(t)
	file := filepath.Join(w.dir, "a b.txt")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(w.dir, "source"), 0700); err != nil {
		t.Fatal(err)
	}
	write("not-selected\nprivate-marker\n@claude\nnot-selected\n")
	args := []string{"thread", "start", "--json", "--request-id", "review", "--file", "a b.txt#L2-L3 -- review", "--file", "source", "inspect-file"}
	for _, replayed := range []bool{false, true} {
		out := w.run(t, "", 0, args...)
		var result usecase.Outcome
		if err := json.Unmarshal([]byte(out), &result); err != nil || result.Replayed != replayed || len(result.Turn.Files) != 2 || result.Turn.Prompt != "inspect-file" || !strings.Contains(result.Turn.Reply.Text, "echo inspect-file") || strings.Contains(out, "private-marker") {
			t.Fatal(out, err)
		}
	}
	write("line1\nchanged\nthird\n")
	w.run(t, "", 1, args...)
	if out := w.run(t, "", 0, "-c", "-p", "inspect-after"); !strings.Contains(out, "echo inspect-after") {
		t.Fatal(out)
	}
	if out := w.run(t, "", 0, "thread", "show", "review"); !strings.Contains(out, "file a b.txt#L2-L3 -- review") || strings.Contains(out, "private-marker") {
		t.Fatal(out)
	}
	write("binary\x00text")
	w.run(t, "", 1, "-p", "--file", "a b.txt", "never-submit")
	data, err := os.ReadFile(filepath.Join(w.dir, "store", "transactions.jsonl"))
	if err != nil || strings.Contains(string(data), "private-marker") || strings.Contains(string(data), "never-submit") {
		t.Fatal(err, "file data on disk or partial submission")
	}
}
