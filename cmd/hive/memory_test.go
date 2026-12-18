package main

import (
	"strings"
	"testing"
)

func TestMemoryThroughCommand(t *testing.T) {
	isolate(t, setup(t))
	invoke(t, 0, "memory", "set", "--global", "--if-revision", "0", "key", "Global Value")
	invoke(t, 0, "memory", "set", "key", "project only")
	invoke(t, 1, "memory", "set", "--global", "--if-revision", "0", "key", "old")
	if v := invoke(t, 0, "memory", "search", "--global", "--json", "value"); !strings.Contains(v, "Global Value") || strings.Contains(v, "project only") {
		t.Fatal(v)
	}
	invoke(t, 0, "memory", "remove", "--global", "key")
	if v := invoke(t, 0, "memory", "list", "--global", "--json"); strings.Contains(v, "Global Value") {
		t.Fatal(v)
	}
	invoke(t, 0, "memory", "undo", "--global", "--if-revision", "2")
	if v := invoke(t, 0, "memory", "show", "--global", "key"); !strings.Contains(v, "Global Value") || !strings.Contains(v, "rev=3") {
		t.Fatal(v)
	}
	invoke(t, 1, "memory", "undo", "--global")
}
