package terminal

import (
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func assertRequest(t *testing.T, command string, want host.Request) {
	t.Helper()
	// Check the full request, including absence of extra grants. Request
	// fields shared by multiple commands should not leak across paths.
	for _, machine := range []bool{false, true} {
		args := strings.Fields(command)
		if machine {
			args = slices.Insert(args, 2, "--json")
		}
		got, json, err := parse(strings.NewReader("stdin\n"), args)
		if err != nil || json != machine || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: got %+v json=%v err=%v, want %+v", args, got, json, err, want)
		}
	}
}

func rejectCommands(t *testing.T, commands ...string) {
	t.Helper()
	for _, command := range commands {
		if _, _, err := parse(nil, strings.Fields(command)); err == nil {
			t.Errorf("accepted %q", command)
		}
	}
}

func TestMemoryCommandsCarryOnlyTheRequestedScopeAndRevision(t *testing.T) {
	assertRequest(t, "memory auto on", host.Request{Op: host.AutoMemory, Project: testProject, Enable: true})
	assertRequest(t, "memory auto --project /link off", host.Request{Op: host.AutoMemory, Project: testProject})
	assertRequest(t, "memory show --global note", host.Request{Op: host.Notes, Project: domain.GlobalMemory, Name: "note"})
	assertRequest(t, "memory search word", host.Request{Op: host.Notes, Project: testProject, Match: "word"})
	assertRequest(t, "memory list", host.Request{Op: host.Notes, Project: testProject})
	assertRequest(t, "memory set --project /link --if-revision 19 note -", host.Request{Op: host.EditNote, Project: testProject, Name: "note", Value: new("stdin\n"), Expected: new(uint64(19))})
	assertRequest(t, "memory remove --if-revision 0 note", host.Request{Op: host.EditNote, Project: testProject, Name: "note", Expected: new(uint64(0))})
	assertRequest(t, "memory undo --global --if-revision 18446744073709551615", host.Request{Op: host.EditNote, Project: domain.GlobalMemory, Undo: true, Expected: new(^uint64(0))})
	rejectCommands(t, "memory add", "memory auto", "memory auto --global on", "memory auto ON", "memory auto off arg", "memory status", "memory list x", "memory auto --project /missing off", "memory undo extra", "memory set --global --project . key v", "memory undo --if-revision 18446744073709551616")
	if _, _, err := parse(nil, []string{"memory", "show", " "}); err == nil {
		t.Fatal("empty note")
	}
	got, _, err := parse(iotest.ErrReader(io.ErrUnexpectedEOF), strings.Fields("memory set --project /absent key -"))
	if !errors.Is(err, errNoProject) || got.Value != nil {
		t.Fatal(got, err)
	}
}

func TestGitInspectionOptionsStayWithTheirCommand(t *testing.T) {
	for _, tt := range []struct {
		args, key  string
		inspection domain.Inspection
	}{
		{"diff th", "", domain.Inspection{Action: "diff"}},
		{"diff th turn", "turn", domain.Inspection{Action: "diff", Source: "turn"}},
		{"diff --source turn th req", "req", domain.Inspection{Action: "diff", Source: "turn"}},
		{"diff --source commit --ignore-space --path file --search word --revision HEAD th", "", domain.Inspection{Action: "diff", Source: "commit", IgnoreSpace: true, Path: "file", Search: "word", Revision: "HEAD"}},
		{"diff --source base --revision main th", "", domain.Inspection{Action: "diff", Source: "base", Revision: "main"}},
		{"status --path file th", "", domain.Inspection{Action: "status", Path: "file"}},
		{"commits --search x th", "", domain.Inspection{Action: "commits", Search: "x"}},
		{"branches th", "", domain.Inspection{Action: "branches"}},
		{"worktrees th", "", domain.Inspection{Action: "worktrees"}},
	} {
		assertRequest(t, "git "+tt.args, host.Request{Op: host.Inspect, Thread: "th", Key: tt.key, Inspection: tt.inspection})
	}
	rejectCommands(t, "git unknown th", "git diff --source turn th", "git status --revision HEAD th", "git worktrees --path x th", "git status th x", "git commits th x", "git diff --source working th req", "git diff --source working --revision main th", "git diff --source turn --revision main th req")
}

func TestQueueEditsAreScopedToOneThread(t *testing.T) {
	assertRequest(t, "queue list th", host.Request{Op: host.Queue, Thread: "th"})
	for _, action := range []string{"pause", "resume"} {
		assertRequest(t, "queue "+action+" th", host.Request{Op: host.ChangeQueue, Thread: "th", Change: usecase.QueueChange{Action: action}})
	}
	for _, action := range []string{"cancel", "now"} {
		assertRequest(t, "queue "+action+" th key", host.Request{Op: host.ChangeQueue, Thread: "th", Change: usecase.QueueChange{Action: action, Key: "key"}})
	}
	assertRequest(t, "queue edit th key -", host.Request{Op: host.ChangeQueue, Thread: "th", Change: usecase.QueueChange{Action: "edit", Key: "key", Text: "stdin\n"}})
	rejectCommands(t, "queue state", "queue list", "queue edit th key", "queue now th", "queue pause th key", "queue list --search z th", "queue pause --unknown th")
}

func TestFlagErrorsDoNotLeaveAnActionOrRevision(t *testing.T) {
	for _, cmd := range []string{
		"git status --unknown th", "queue list --everything th", "memory undo --if-revision 18446744073709551616",
	} {
		q, _, err := parse(nil, strings.Fields(cmd))
		if err == nil || q.Op != "" || q.Expected != nil {
			t.Fatal(cmd, q, err)
		}
	}
	if commandFlags("local", new(bool)).Output() != io.Discard {
		t.Fatal("parser writes to the process stderr")
	}
	if q, _, err := parse(nil, []string{"usage", "--refresh"}); err != nil || q.Provider != "codex" || q.Thread != "" {
		t.Fatal(q, err)
	}
}
