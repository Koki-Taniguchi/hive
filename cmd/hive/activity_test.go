package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToolOutputSeparatedFromAnswersAndJournal(t *testing.T) {
	w := setup(t)
	for _, mode := range []string{"", "all", "none", "failures", "final", "typo", "verbose", "json"} {
		args := []string{"-p"}
		if mode == "verbose" || mode == "json" {
			args = append(args, "--verbose")
		}
		if mode == "json" {
			args = append(args, "--json")
		}
		c := w.cmd(t.Context(), append(args, "tool-preview")...)
		c.Env = append(c.Env, "HIVE_NO_SERVER=1", "HIVE_ACTIVITY="+mode, "GOCOVERDIR="+t.TempDir())
		var stderr bytes.Buffer
		c.Stderr = &stderr
		out, e := c.Output()
		if e != nil {
			t.Fatal(mode, e, stderr.String())
		}
		if mode == "json" {
			if !json.Valid(out) || !strings.Contains(string(out), `"exit_code":0`) || !strings.Contains(string(out), `"scripts":{"1":"test-private\narg"}`) || strings.Contains(string(out), "preview text") || stderr.Len() != 0 {
				t.Fatal(string(out), stderr.String())
			}
		} else if string(out) != "echo tool-preview\n" {
			t.Fatal(string(out))
		}
		log := stderr.String()
		if strings.Contains(log, "\033") || strings.Contains(log, "\007") || strings.Contains(log, "Bash") != (mode == "verbose" || mode == "all") || strings.Contains(log, "preview text") != (mode == "verbose") || strings.Contains(log, "  #1 │ test-private\n  #1 │ arg\n") != (mode == "verbose") {
			t.Fatal(mode, log)
		}
	}
	data, err := os.ReadFile(filepath.Join(w.dir, "store", "transactions.jsonl"))
	if err != nil || !bytes.Contains(data, []byte(`"exit_code":0`)) || !bytes.Contains(data, []byte(`"scripts":{"1":"test-private\narg"}`)) {
		t.Fatal(err)
	}
	for _, bad := range []string{"command-ephemeral", "preview text", "bad-command", "native-"} {
		if bytes.Contains(data, []byte(bad)) {
			t.Fatal("transient detail in journal", bad)
		}
	}
}
