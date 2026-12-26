package terminal

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

func TestHelpRequestsShowTheirOwnCommand(t *testing.T) {
	for line, want := range map[string][2]string{
		"thread --help":              {"hive thread list", "hive queue"},
		"thread help":                {"hive thread list", "hive queue"},
		"thread start --help":        {"--detach", "hive queue"},
		"thread start --json -h":     {"--branch", "hive queue"},
		"thread list --help":         {"hive thread list", "--detach"},
		"queue add --help":           {"--detach", "hive thread"},
		"git diff --help":            {"--ignore-space", "hive worktree"},
		"memory list --help":         {"--global", "hive usage"},
		"usage --help":               {"--group-by", "hive memory"},
		"providers --models --help":  {"--refresh", "hive import"},
		"exec --help":                {"--output-format", "hive serve"},
		"fork -h":                    {"hive fork", "hive serve"},
		"resume --help":              {"hive resume", "hive serve"},
		"-p --provider codex --help": {"--output-format", "hive serve"},
		"-r --help":                  {"hive resume", "hive serve"},
	} {
		code, out, log := client(t, nil, "", false, strings.Fields(line)...)
		if code != 0 || log != "" || !strings.Contains(out, want[0]) || strings.Contains(out, want[1]) {
			t.Errorf("%s: %d %s\n%s", line, code, log, out)
		}
	}
	for line, prompt := range map[string]string{"-p -- --help": "--help", "-p --model --help hi": "hi", "exec help": "help"} {
		if l, err := parseLaunch(fixtureProjects{}, strings.Fields(line)); err != nil || l.prompt != prompt {
			t.Error(line, l.prompt, err)
		}
	}
	if q, _, err := parse(nil, []string{"thread", "send", "id", "--help"}); err != nil || q.Submit.Text != "--help" {
		t.Error(q.Submit.Text, err)
	}
}

func TestErrorTextOmitsTheSystemCall(t *testing.T) {
	file := &fs.PathError{Op: "statat", Path: "nope.txt", Err: fs.ErrNotExist}
	for want, err := range map[string]error{
		"nope.txt: file does not exist":             file,
		"cannot read nope.txt: file does not exist": fmt.Errorf("cannot read %w", file),
		"other": errors.New("other"),
	} {
		if got := ErrorText(err); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
