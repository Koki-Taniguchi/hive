package main

import (
	"strings"
	"testing"
)

func TestAutomaticPreferenceFromPrint(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	invoke(t, 0, "memory", "auto", "on")
	out := invoke(t, 0, "-p", "--json", "今後は変更の前にテストを実行して")
	if !strings.Contains(out, "memory_note") {
		t.Fatal(out)
	}
	log := invoke(t, 0, "memory", "list")
	for _, word := range []string{"auto-saved", "codex", "変更の前にテストを実行して", "rev=2"} {
		if !strings.Contains(log, word) {
			t.Fatal(log)
		}
	}
	invoke(t, 0, "memory", "undo")
	invoke(t, 0, "-p", "--no-memory", "今後は変更の前にテストを実行して")
	if out := invoke(t, 0, "memory", "list"); strings.Contains(out, "変更の前に") {
		t.Fatal(out)
	}
}
