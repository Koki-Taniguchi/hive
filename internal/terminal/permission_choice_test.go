package terminal

import (
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestOneOffPermissionCannotSurviveASecondSubmission(t *testing.T) {
	for _, saved := range []policy.Permission{"", policy.Default, policy.WorkspaceWrite, policy.Bypass} {
		for _, next := range []policy.Permission{"", policy.Default, policy.Auto, policy.Bypass} {
			for _, thread := range []string{"", "existing"} {
				choice := permissionChoice{saved: saved, next: next}
				want := usecase.Submit{Thread: thread, Permission: next}
				if thread != "" {
					want.ExpectedPermission = policy.Permission(saved.Name())
				}
				for range 2 {
					got := usecase.Submit{Thread: thread}
					choice.apply(&got)
					if got != want || choice.saved != saved {
						t.Fatalf("saved=%q next=%q got=%+v want=%+v", saved, next, got, want)
					}
					if next == policy.Bypass {
						want.Permission = policy.Default
					}
				}
			}
		}
	}
}

func TestPermissionMenuListsOnlyProviderModesAndNeverGrantsThem(t *testing.T) {
	for provider, options := range map[string]string{
		"codex":  "default | workspace-write | auto | bypassPermissions",
		"claude": "default | acceptEdits | auto | bypassPermissions",
		"pi":     "default | bypassPermissions",
		"agy":    "default | auto | bypassPermissions",
	} {
		for _, plan := range []bool{false, true} {
			p := permissionChoice{saved: policy.Auto, next: policy.Default, plan: plan}
			old := p
			var out, log strings.Builder
			c := Client{Out: &out, Err: &log}
			c.permissions(provider, &p, "")
			menu := out.String()
			if p != old || log.Len() != 0 || !strings.Contains(menu, "/permissions <mode>  "+options+"\n") ||
				!strings.Contains(menu, "bypassPermissions applies to the next turn only") || strings.Contains(menu, "Currently in plan mode") != plan ||
				strings.Contains(menu, "Next turn  "+provider+"  default") == plan {
				t.Fatal(provider, plan, p, menu, log.String())
			}
		}
	}
}

func TestPermissionChangesAndInvalidChoices(t *testing.T) {
	for _, plan := range []bool{false, true} {
		for _, mode := range []policy.Permission{policy.WorkspaceWrite, policy.Bypass, policy.Default} {
			var out, log strings.Builder
			p := permissionChoice{saved: policy.Auto, plan: plan}
			c := Client{Out: &out, Err: &log}
			c.permissions("codex", &p, string(mode))
			label := map[policy.Permission]string{policy.WorkspaceWrite: "workspace-write", policy.Bypass: "bypassPermissions (once)"}[mode]
			if p != (permissionChoice{saved: policy.Auto, next: mode}) || p.display() != label ||
				strings.Contains(out.String(), "Exited plan mode") != plan || strings.Contains(log.String(), "/permissions default") != (mode == policy.Bypass) {
				t.Fatal(plan, mode, p, out.String(), log.String())
			}
			out.Reset()
			log.Reset()
			c.permissions("codex", &p, "acceptEdits")
			want := mode
			if mode == policy.Bypass {
				want = policy.Default
			}
			if p.next != want || p.saved != policy.Auto || out.Len() != 0 || !strings.Contains(log.String(), "acceptEdits") {
				t.Fatal(p, log.String())
			}
		}
	}
	if (permissionChoice{}).display() != "" {
		t.Fatal("unexpected default label")
	}
}
