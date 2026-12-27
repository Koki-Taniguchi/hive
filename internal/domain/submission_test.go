package domain

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestProjectIdentityIsACleanAbsolutePath(t *testing.T) {
	for _, path := range []string{"/", "/案件", "/a/.b", "/a/.../b", "/project with spaces"} {
		if !ValidProject(path) || !ValidMemoryScope(path) {
			t.Errorf("valid project rejected: %q", path)
		}
	}
	for _, path := range []string{"", "project", "//project", "/project/", "/p/.", "/./p", "/p//q", "/p/../q", "/bad\x00", "/bad\xff", "@other"} {
		if ValidProject(path) || ValidMemoryScope(path) {
			t.Errorf("invalid project accepted: %q", path)
		}
	}
	if ValidProject(GlobalMemory) || !ValidMemoryScope(GlobalMemory) {
		t.Fatal("global notes must have their own scope")
	}
}

func TestSubmitBoundaries(t *testing.T) {
	key := strings.Repeat("z", 128)
	model := strings.Repeat("é", 128)
	text := strings.Repeat("界", 120_000)
	for _, v := range []Submission{
		{Key: key, Project: "/案件", Model: model, Text: text},
		{Key: "0", Thread: key, Text: "x", HistoryBudget: 1024},
		{Key: "_", Project: "/", Text: "x", HistoryBudget: 64_000, Effort: policy.EffortHigh},
		{Key: "tmp", Project: "/p", Text: "ok", Temporary: true},
		{Key: "sh", Project: "/p", Text: strings.Repeat("界", 100_000), ShellContext: strings.Repeat("a", 20_000)},
	} {
		if err := v.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []Submission{
		{Key: "../k"}, {Key: key + "x"}, {Thread: "../k"}, {Thread: key + "x"},
		{Project: "relative"}, {Project: "/invalid\xff"}, {Project: "/bad\x00dir"},
		{HistoryBudget: -1}, {HistoryBudget: 1023}, {HistoryBudget: 64001},
		{Text: "\t \n　"}, {Text: "\xff"}, {Text: text + "!"},
		{Text: "   ", ShellContext: "output"},
		{Text: "ok", ShellContext: "\xff"},
		{Text: text, ShellContext: "!"},
		{Effort: "invalid"},
		{Model: "--bad"}, {Model: "bad\r"}, {Model: "bad\n"}, {Model: "bad\x00"}, {Model: "\xff"}, {Model: model + "x"},
	} {
		if invalid.Key == "" {
			invalid.Key = "k"
		}
		if invalid.Text == "" {
			invalid.Text = "ok"
		}
		if invalid.Thread == "" && invalid.Project == "" {
			invalid.Project = "/p"
		}
		if err := invalid.Validate(); err == nil {
			t.Error("invalid submit accepted", invalid.Key, invalid.Thread, invalid.Model, len(invalid.Text), invalid.HistoryBudget)
		}
	}
	for _, v := range []Submission{
		{Key: "k", Text: "ok"},
		{Thread: "id", Text: "ok"},
		{Key: "k", Thread: "id", Project: "/p", Text: "ok"},
		{Key: "k", Thread: "id", Text: "ok", Temporary: true},
		{Key: "k", Project: "/p", Text: "ok", Temporary: true, MCP: true},
		{Key: "k", Project: "/p", Text: "ok", Temporary: true, Delegate: true},
		{Key: "k", Project: "/p"},
	} {
		if v.Validate() == nil {
			t.Fatal(v)
		}
	}
}

func TestForkAndCleanWorkspaceOptions(t *testing.T) {
	for _, s := range []Submission{
		{Project: "/p", WorkspaceOnly: true},
		{Parent: "original", WorkspaceOnly: true, AtTurn: "earlier"},
		{Parent: "original", WorkspaceOnly: true, Checkpoints: true},
		{Parent: "original", WorkspaceOnly: true, Worktree: true},
		{Parent: "invalid!"},
		{Parent: "id"},
		{Parent: "original", Thread: "another"},
		{Parent: "original", Project: "/other"},
		{Parent: "original", Scratch: true},
		{Parent: "original", AtTurn: "invalid!"},
		{Project: "/p", AtTurn: "turn"},
		{Thread: "other", AtTurn: "turn"},
	} {
		s.Key, s.Text = "id", "ask"
		if err := s.Validate(); err == nil {
			t.Error(s)
		}
	}
	for _, s := range []Submission{{Parent: "p", WorkspaceOnly: true}, {Parent: "p", AtTurn: "earlier", Worktree: true}, {Parent: "p", Checkpoints: true}} {
		s.Key, s.Text = "id", "ask"
		if err := s.Validate(); err != nil {
			t.Error(s, err)
		}
	}
}

func TestMemoryToolAccessRequiresSpecificGrants(t *testing.T) {
	for mask := range 32 {
		s := Submission{Key: "id", Thread: "thread", Text: "read", IncludeMemory: mask&1 != 0, SkipMemory: mask&2 != 0, MCP: mask&4 != 0, ReadThreads: mask&8 != 0, WriteMemory: mask&16 != 0}
		allowed := !(s.IncludeMemory && s.SkipMemory)
		if !s.MCP && (s.WriteMemory || s.ReadThreads) {
			allowed = false
		}
		if !s.IncludeMemory && s.WriteMemory {
			allowed = false
		}
		if (s.Validate() == nil) != allowed {
			t.Errorf("grant mask %05b: got %v", mask, s.Validate())
		}
	}
}

func TestSubmissionValidatesWorkspaceBeforeAccepting(t *testing.T) {
	for _, invalid := range []Submission{
		{Thread: "existing", Worktree: true},
		{Project: "/p", Branch: "feature"},
		{Project: "/p", Worktree: true, Base: "-option"},
		{Project: "/p", Scratch: true},
	} {
		invalid.Key, invalid.Text = "new", "prompt"
		if err := invalid.Validate(); err == nil {
			t.Errorf("accepted workspace flags %+v", invalid)
		}
	}
	for _, allowed := range []Submission{
		{Scratch: true}, {Project: "/p", Worktree: true, Base: "main", Branch: "task"},
	} {
		allowed.Key, allowed.Text = "new", "prompt"
		if err := allowed.Validate(); err != nil {
			t.Error(allowed, err)
		}
	}
}

func TestWorkspaceFlagsOnlyAllowedForANewCheckout(t *testing.T) {
	for _, s := range []Submission{
		{Thread: "old", Worktree: true}, {Thread: "old", Checkpoints: true}, {Thread: "old", Scratch: true},
		{Branch: "topic"}, {Base: "main"},
		{Scratch: true, Worktree: true}, {Scratch: true, Checkpoints: true}, {Scratch: true, Project: "/p"},
	} {
		if err := s.validateWorkspace(); err == nil {
			t.Error(s)
		}
	}
	for _, s := range []Submission{{Thread: "old"}, {Checkpoints: true}, {Scratch: true}, {Worktree: true, Base: "main", Branch: "topic", Checkpoints: true}} {
		if err := s.validateWorkspace(); err != nil {
			t.Error(s, err)
		}
	}
}

func TestWorkspaceGitNameByteLimits(t *testing.T) {
	exact := strings.Repeat("漢", 80)
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{exact, true}, {exact + "a", false}, {"-option", false}, {"topic-", true},
		{"bad\xff", false}, {"bad name", false}, {"a\tb", false}, {"a\nb", false}, {"a\rb", false}, {"a\x00b", false},
	} {
		for _, c := range []Submission{{Worktree: true, Branch: tc.name}, {Worktree: true, Base: tc.name}} {
			if (c.validateWorkspace() == nil) != tc.ok {
				t.Errorf("%q accepted=%t", tc.name, !tc.ok)
			}
		}
	}
}

func TestHistoryBudgetUsesByteLimits(t *testing.T) {
	for input, want := range map[int]int{0: 64000, 1: 0, 1023: 0, 1024: 1024, 64000: 64000, 64001: 0} {
		got, err := HistoryBudget(input)
		if got != want || (err == nil) != (want != 0) {
			t.Error(input, got, err)
		}
	}
}
