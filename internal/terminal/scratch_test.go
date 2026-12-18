package terminal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestScratchDoesNotChangePreviousProjectNotes(t *testing.T) {
	var projects []string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.AutoMemory, host.EditNote:
			projects = append(projects, q.Project)
		case host.Notes:
			projects = append(projects, q.Project)
			return host.Response{Memory: &domain.Memory{Project: q.Project}}, nil
		case host.Send:
			if !q.Submit.Scratch || q.Submit.Project != "" {
				t.Fatal(q.Submit)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Project: "/scratch/unique", Target: policy.Target{Provider: "codex"}}}), nil
		case host.Usage:
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	n, out, log := client(t, api, "/scratch\n/status\n/memory auto on\n/memory set name value\n/memory\n/global-memory\nask\n/memory\n/exit\n", true)
	if n != 0 || !slices.Equal(projects, []string{domain.GlobalMemory, "/scratch/unique"}) || strings.Count(log, "scratch workspace is assigned") != 3 || strings.Contains(out, "Workspace  "+testProject) {
		t.Fatalf("projects %q\nstdout %s\nstderr %s", projects, out, log)
	}
}

func TestDetachedScratchResolvesOnlyItsOwnDirectory(t *testing.T) {
	valid := domain.Thread{ID: "fresh", Project: "/dedicated", Workspace: domain.Workspace{Directory: "/dedicated", Scratch: true}}
	wrong := valid
	wrong.ID = "other"
	moved := valid
	moved.Workspace.Directory = testProject
	regular := valid
	regular.Workspace.Scratch = false
	for _, th := range []domain.Thread{wrong, moved, regular, {ID: "fresh", Workspace: domain.Workspace{Scratch: true}}} {
		if dir, ok := scratchProject("fresh", &usecase.ThreadStatus{Thread: th}); ok || dir != "" {
			t.Fatal(th, dir, ok)
		}
	}
	if _, ok := scratchProject("fresh", nil); ok {
		t.Fatal("missing status")
	}
	for _, failFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "immediate", true: "retry"}[failFirst], func(t *testing.T) {
			var projects []string
			checks := 0
			valid := valid
			api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				switch q.Op {
				case host.Send:
					if !q.Detach || !q.Submit.Scratch || q.Submit.Project != "" {
						t.Fatal(q)
					}
					valid.ID = q.Submit.Key
					return host.Response{Accepted: &domain.Effect{Thread: valid.ID, Key: q.Submit.Key}}, nil
				case host.Status:
					if q.Thread != valid.ID {
						t.Fatal(q)
					}
					checks++
					result := host.Response{Status: &usecase.ThreadStatus{Thread: valid}}
					if checks == 1 && failFirst {
						return result, errors.New("unavailable")
					}
					return result, nil
				case host.EditNote:
					projects = append(projects, q.Project+" "+q.Name)
				case host.Usage:
				default:
					t.Fatal(q)
				}
				return host.Response{}, nil
			})
			n, out, log := client(t, api, "/scratch\n/clear\n/bg test\n/memory set first ok\n/status\n/memory set second ok\n/exit\n", true)
			want := []string{"/dedicated first", "/dedicated second"}
			if failFirst {
				want = want[1:]
			}
			if n != 0 || checks != 2 || !slices.Equal(projects, want) || strings.Contains(log, "scratch workspace is assigned") != failFirst {
				t.Fatal(n, checks, projects, out, log)
			}
		})
	}
}
