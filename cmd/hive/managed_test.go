package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedPolicyLimitsOrdinaryTurns(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Chdir(w.dir)
	put := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(w.dir, "store", "managed-policy.json"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	invoke(t, 0, "thread", "start", "--request-id", "before", "--provider", "codex", "--model", "other", "hi")
	put(`{"version":1,"max_permission":"workspace-write","denied_providers":["pi"],"defaults":{"provider":"codex","model":"test"},"locked":["model"]}`)
	invoke(t, 0, "-p", "hi") // takes the managed model
	for want, args := range map[string][]string{
		`permission mode "bypassPermissions" exceeds "workspace-write"`: {"-p", "--permission-mode", "bypassPermissions", "hi"},
		`provider "pi" is denied`:   {"-p", "--provider", "pi", "hi"},
		`model is locked to "test"`: {"-p", "--model", "other", "hi"},
	} {
		if text := invoke(t, 1, args...); !strings.Contains(text, "blocked by managed policy: "+want) {
			t.Error(args, text)
		}
	}
	if text := invoke(t, 1, "thread", "send", "before", "again"); !strings.Contains(text, `model is locked to "test"`) {
		t.Error("an older conversation passed", text)
	}
	put(`{"version":1,"unknown":true}`)
	invoke(t, 1, "-p", "hi")
}
