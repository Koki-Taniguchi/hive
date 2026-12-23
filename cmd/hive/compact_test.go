package main

import (
	"strings"
	"testing"
)

func TestCompactInNewProcesses(t *testing.T) {
	w := setup(t)
	w.run(t, "", 0, "thread", "start", "--request-id", "root", "first-group")
	big := strings.Repeat("big-middle", 1200)
	w.run(t, "", 0, "-c", "-p", big)
	w.run(t, "", 0, "-c", "-p", "last-group")
	if raw := w.run(t, "", 0, "thread", "compact", "--json", "root"); strings.TrimSpace(raw) != `{"compacted":3}` {
		t.Fatal(raw)
	}
	if raw := w.run(t, "", 0, "thread", "status", "root"); !strings.Contains(raw, "Compacted through") {
		t.Fatal(raw)
	}
	if raw := w.run(t, "", 0, "-c", "-p", "check-compact"); raw != "echo check-compact\n" {
		t.Fatal(raw)
	}
	if raw := w.run(t, "", 0, "thread", "show", "root"); !strings.Contains(raw, big) {
		t.Fatal("original conversation changed")
	}
}
