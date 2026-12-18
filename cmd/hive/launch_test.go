package main

import (
	"encoding/json"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
	"strings"
	"testing"
)

func TestNativeCommandForms(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "thread", "start", "--request-id", "old", "one")
	invoke(t, 0, "thread", "pin", "old")
	invoke(t, 0, "thread", "start", "--request-id", "latest", "two")
	invoke(t, 0, "thread", "start", "--request-id", "elsewhere", t.TempDir(), "three")
	for _, tt := range []struct{ line, id string }{{"-c -p hello", "latest"}, {"exec resume --last hello", "latest"}, {"-r old -p reply", "old"}, {"--resume one --print reply", "old"}} {
		var result usecase.Outcome
		text := invoke(t, 0, append(strings.Fields(tt.line), "--json")...)
		if err := json.Unmarshal([]byte(text), &result); err != nil || result.Turn.At.Thread != tt.id {
			t.Fatal(tt, text, err)
		}
	}
	invoke(t, 1, "--resume", "elsewhere", "--print", "stay")
	invoke(t, 0, "resume", "--all", "elsewhere", "--print", "next")
	invoke(t, 0, "--continue", "--fork-session", "-p", "forked")
	if raw := invoke(t, 0, "thread", "show", "old"); strings.Contains(raw, "forked") {
		t.Fatal(raw)
	}
}
