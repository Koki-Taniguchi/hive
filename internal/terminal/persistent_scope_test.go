package terminal

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Each prompt asks once to run the command after "run", or else to push. The
// decision is recorded.
func askingAPI(t *testing.T, past []domain.Turn, allowed map[string]bool) fakeAPI {
	old := domain.Thread{ID: "old", Project: testProject, Target: policy.Target{Provider: "claude"}}
	return fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{old}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: old, Turns: past}}, nil
		case host.Send:
			h.Started(q.Submit.ThreadID(), q.Submit.Key)
			_, command, ok := strings.Cut(q.Submit.Text, "run ")
			if !ok {
				command = "git push"
			}
			allowed[q.Submit.Text] = h.Confirm(ctx, agent.Approval{
				Run: q.Submit.Key, Action: "claude Bash", Details: `{"command":"` + command + `"}`, Dir: testProject,
			}).Allow
			return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Target: old.Target}}), nil
		}
		return host.Response{}, nil
	})
}

func TestAlwaysAllowEndsWithTheConversationAndNeverLiftsABan(t *testing.T) {
	allowed := map[string]bool{}
	code, _, logs := client(t, askingAPI(t, nil, allowed), strings.Join([]string{
		"first, run ./deploy.sh", "always",
		"second, run ./deploy.sh",
		"pushしないで。run git push",
		"/clear",
		"third, run ./deploy.sh", "no",
		"/exit",
	}, "\n")+"\n", true, "--persistent")
	want := map[string]bool{
		"first, run ./deploy.sh": true, "second, run ./deploy.sh": true, "pushしないで。run git push": false, "third, run ./deploy.sh": false,
	}
	for prompt, allow := range want {
		if got, asked := allowed[prompt]; !asked || got != allow {
			t.Errorf("%q: asked %v, allowed %v, want %v", prompt, asked, got, allow)
		}
	}
	if code != 0 || t.Failed() {
		t.Fatal(code, logs)
	}
}

// A restriction ends an earlier "always", and naming the subject again does not
// bring it back.
func TestAlwaysAllowDoesNotOutliveARestriction(t *testing.T) {
	for _, restriction := range []string{"no push and no network, run ls", "/persistent rule no push"} {
		allowed := map[string]bool{}
		code, _, logs := client(t, askingAPI(t, nil, allowed), strings.Join([]string{
			"first, run ./deploy.sh", "always",
			restriction,
			"Why did the push fail?", "no",
			"second, run ./deploy.sh", "always",
			"third, run ./deploy.sh",
			"Did the push work?", "no",
			"/exit",
		}, "\n")+"\n", true, "--persistent")
		for prompt, allow := range map[string]bool{
			"first, run ./deploy.sh": true, "Why did the push fail?": false, "second, run ./deploy.sh": true, "third, run ./deploy.sh": true, "Did the push work?": false,
		} {
			if got, asked := allowed[prompt]; !asked || got != allow {
				t.Errorf("%s, %q: asked %v, allowed %v, want %v", restriction, prompt, asked, got, allow)
			}
		}
		if code != 0 || t.Failed() {
			t.Fatal(code, logs)
		}
	}
}

func TestLongRuleSurvivesClear(t *testing.T) {
	pg := newPersistentGuardian(true)
	defer pg.close()
	pg.addRule(strings.Repeat("x ", 2500) + "read-only")
	for range 2 {
		dec, handled, _ := Client{Err: io.Discard}.evaluatePersistentApproval(t.Context(), pg, "t", agent.Approval{Action: "claude Bash", Details: `{"command":"mkdir docs"}`, Dir: testProject})
		if !handled || dec.Allow {
			t.Fatal(dec, handled)
		}
		pg.reset("")
	}
}

func TestResumeKeepsEarlierRestrictions(t *testing.T) {
	past := []domain.Turn{{Key: "k", Prompt: "絶対にpushしないで", Status: domain.Completed}}
	steered := []domain.Turn{{Key: "k", Prompt: "進めて", Status: domain.Completed, Steers: []domain.Steer{{Key: "s", Text: "pushしないで", Delivery: agent.Accepted}}}}
	for name, c := range map[string]struct {
		line string
		args []string
		past []domain.Turn
	}{
		"at start":          {"", []string{"--persistent", "-r", "old"}, past},
		"/resume":           {"/resume old\n", []string{"--persistent"}, past},
		"sent during a run": {"", []string{"--persistent", "-r", "old"}, steered},
	} {
		t.Run(name, func(t *testing.T) {
			allowed := map[string]bool{}
			code, _, logs := client(t, askingAPI(t, c.past, allowed), c.line+"continue\nyes\n/exit\n", true, c.args...)
			got, asked := allowed["continue"]
			if code != 0 || !asked || got || strings.Contains(logs, "Approval required") {
				t.Fatal(code, asked, got, logs)
			}
		})
	}
}

func TestCommandsRejectArgumentsTheyIgnore(t *testing.T) {
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			t.Error("sent", q.Submit)
		case host.List:
			return host.Response{Threads: []domain.Thread{{ID: "old", Project: testProject}}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: domain.Thread{ID: "old", Project: testProject}}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: "old", Project: testProject}}}, nil
		}
		return host.Response{}, nil
	})
	_, out, logs := client(t, api, "/new bogus\n/scratch bogus\n/help bogus\n/status bogus\n/steps bogus\n/bg\n/global-memory bogus\n/resume old\n/stop\n/exit\n", true)
	for _, want := range []string{
		"/new [codex|claude|agy|pi]", "/scratch [codex|claude|agy|pi]", "/help takes no arguments", "/status takes no arguments", "/steps takes no arguments",
		"/bg <text>", "/global-memory on|off|list|show", "No active run to stop",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "bogus") || t.Failed() {
		t.Error(out, logs)
	}
}
