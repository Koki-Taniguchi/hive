package terminal

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestTypingPreparesTheNextTurnOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active := ""
		var calls []host.Request
		c := Client{API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			switch q.Op {
			case host.Prepare:
				calls = append(calls, q)
			case host.Status:
				return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: q.Thread, Active: active}, CanSteer: true}}, nil
			case host.Usage:
			default:
				t.Error(q.Op)
			}
			return host.Response{}, nil
		})}
		orch := newOrchestratorState(domain.DefaultTeam(), true)
		d := dialogue{id: "thread", dir: "/p", provider: "claude", busy: "steer"}
		var early earlyStart
		type_ := func(texts ...string) {
			for _, text := range texts {
				early.typed(t.Context(), c, text, d, orch, submissionOptions{key: "k", mcp: true})
			}
			synctest.Wait()
		}
		type_("", "  ", "/", "/mo", "!ls", `\!`)
		if early.asked || len(calls) != 0 {
			t.Fatal("prepared for a command")
		}
		type_("秘", "秘密", "秘密の話")
		if len(calls) != 1 {
			t.Fatal(calls)
		}
		s := calls[0].Submit
		if !calls[0].Background || s.Text != "" || s.TeamGuide != "" || s.Thread != "thread" || s.Provider != "codex" || s.Model != "gpt-6.3-astra" || !s.MCP || !s.Delegate || !s.AutoDelegate || s.DelegateTargets == "" {
			t.Fatalf("%+v", calls[0])
		}
		if d.provider != "claude" || orch.lastRole != "" {
			t.Fatal("changed the visible state")
		}

		// The pinned model is used without orchestration.
		calls, early, orch.enabled = nil, earlyStart{}, false
		if type_("a"); len(calls) != 1 || calls[0].Submit.Provider != "claude" || calls[0].Submit.Delegate {
			t.Fatal(calls)
		}
		calls = nil
		for _, change := range []func(*dialogue){
			func(d *dialogue) { d.fork = true },
			func(d *dialogue) { d.reuse = "x" },
			func(d *dialogue) { d.access.plan = true },
			func(d *dialogue) { d.id, d.worktree = "", true },
			func(d *dialogue) { d.id, d.scratch = "", true },
			func(*dialogue) { active = "run" }, // started by another terminal
		} {
			saved := d
			early = earlyStart{}
			change(&d)
			type_("a")
			d = saved
		}
		if len(calls) != 0 {
			t.Fatal(calls)
		}
	})
}
