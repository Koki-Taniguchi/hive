package terminal

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDialogueSelectsMatchingSavedModeAndModel(t *testing.T) {
	selected := domain.Thread{ID: "t", Target: policy.Target{Provider: "claude", Model: "opus"}, Permission: policy.AcceptEdits}
	for _, tc := range []struct {
		provider, model string
		fork            bool
		label, choice   string
	}{
		{"", "", false, "t", "claude/opus acceptEdits"},
		{"claude", "", false, "t", "claude/opus acceptEdits"},
		{"claude", "sonnet", false, "t", "claude/sonnet acceptEdits"},
		{"codex", "", false, "t", "codex"},
		{"codex", "other", false, "t", "codex/other"},
		{"", "", true, "t fork", "claude/opus"},
	} {
		d := newDialogue(launch{selected: selected, dir: testProject, provider: tc.provider, model: tc.model, fork: tc.fork, skip: true})
		if d.label() != tc.label || d.choice() != tc.choice || !d.skip || d.dir != testProject {
			t.Fatal(tc, d, d.label(), d.choice())
		}
	}
	d := newDialogue(launch{initialPermission: policy.Auto, permission: policy.WorkspaceWrite})
	if d.label() != "new" || d.choice() != "codex workspace-write" || d.access.saved != policy.Auto {
		t.Fatal(d)
	}
	d.share = true
	if d.choice() != "codex workspace-write +memory" {
		t.Fatal(d.choice())
	}
	d.busy, d.global = "queue", true
	if d.choice() != "codex workspace-write +memory +global busy=queue" {
		t.Fatal(d.choice())
	}
}

func TestDialogueClearKeepsOnlyTheWorkspaceReferenceAndTarget(t *testing.T) {
	d := dialogue{id: "existing", fork: true, provider: "codex", model: "m", dir: "/origin", busy: "steer", share: true, global: true, access: permissionChoice{plan: true}}
	want := dialogue{reuse: "existing", provider: "codex", model: "m", dir: "/origin", busy: "steer", skip: true, access: permissionChoice{next: policy.Default}}
	for range 2 {
		d.clear(true)
		if d != want {
			t.Fatalf("got %+v want %+v", d, want)
		}
	}
	d.applied(host.Send, host.Response{Accepted: &domain.Effect{Thread: "new"}})
	if d.reuse != "" || d.id != "new" || d.access != (permissionChoice{saved: policy.Default}) {
		t.Fatal(d)
	}
}

func TestDialogueChangingProjectsAndCancellingSelection(t *testing.T) {
	cfg := domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{"claude": {Permission: policy.Auto, Model: "model"}}}}
	old := dialogue{dir: testProject, id: "t", provider: "pi", model: "old", access: permissionChoice{next: policy.Bypass}, busy: "queue", share: true, global: true, fork: true}
	for _, tc := range []struct{ cmd, arg, label, choice, base string }{
		{"/new", "", "new", "pi busy=queue", ""},
		{"/new", "claude", "new", "claude/model auto busy=queue", ""},
		{"/worktree", "topic", "new worktree", "pi busy=queue", "topic"},
		{"/scratch", "claude", "new scratch", "claude busy=queue", ""},
	} {
		t.Run(tc.cmd+tc.arg, func(t *testing.T) {
			d := old
			d.start(tc.cmd, tc.arg, true, cfg)
			if d.label() != tc.label || d.choice() != tc.choice || d.base != tc.base || !d.skip || d.dir != testProject || d.id != "" {
				t.Fatal(d, d.label(), d.choice())
			}
			before := d
			d.resume(domain.Thread{}, false)
			if d != before {
				t.Fatal("cancel changed state", d)
			}
			d.resume(domain.Thread{ID: "selected", Project: "/other", Plan: true, Target: policy.Target{Provider: "codex", Model: "m"}}, false)
			want := dialogue{id: "selected", dir: "/other", provider: "codex", model: "m", busy: "queue", access: permissionChoice{plan: true}}
			if d != want {
				t.Fatalf("got %+v want %+v", d, want)
			}
		})
	}
}

func TestDialogueAppliesOnlyEffectsOfOneResponse(t *testing.T) {
	d := dialogue{dir: "/old", busy: "reject", fork: true, id: "parent", share: true, global: true, access: permissionChoice{saved: policy.Auto}}
	unchanged := d
	d.applied(host.Notes, host.Response{})
	if d != unchanged {
		t.Fatal(d)
	}
	d.applied(host.AutoMemory, host.Response{})
	if d.share || d.skip || !d.global || !d.fork {
		t.Fatal(d)
	}
	d.skip = true
	d.applied(host.AutoMemory, host.Response{})
	if d.skip {
		t.Fatal(d)
	}
	turn := displayedTurn()
	turn.At.Permission, turn.At.Project = policy.Auto, "/new"
	d.applied(host.Send, host.Response{Outcome: &usecase.Outcome{Turn: turn}})
	want := dialogue{dir: "/new", busy: "reject", global: true, id: "current", provider: "pi", access: permissionChoice{saved: policy.Auto}}
	if d != want {
		t.Fatalf("got %+v want %+v", d, want)
	}
	for _, op := range []host.Op{host.Rewind, host.Send} {
		d := dialogue{id: "current", access: permissionChoice{next: policy.Bypass, plan: true}}
		var reply host.Response
		if op == host.Send {
			reply.Accepted = &domain.Effect{Thread: "current"}
		}
		d.applied(op, reply)
		if d.access != (permissionChoice{saved: policy.Default, plan: true}) {
			t.Fatal(op, d)
		}
	}
}
