package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestComparisonArgs(t *testing.T) {
	reject := fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		t.Fatal("unwanted dispatch")
		return host.Response{}, nil
	})
	for _, cmd := range []string{
		"--provider pi --provider claude", "-c -p --provider pi --provider codex x", "-p --provider pi --provider codex -m a x", "-p --provider codex/ x", "-p --provider /a x", "-p --model m --provider codex/m x",
		"thread start --provider= p", "thread start --provider pi/ p", "thread start --provider pi/m --model m p",
		"thread start --provider pi --provider agy --branch name x", "thread start --provider pi --provider agy --scratch x", "thread start --provider pi --provider agy --model name x",
		"thread send --provider a --provider b id x", "thread fork --provider a --provider b root x", "thread configure --provider a --provider b root",
	} {
		if n, _, log := client(t, reject, "", true, strings.Fields(cmd)...); n != 1 {
			t.Fatal(n, cmd, log)
		}
	}
	for _, cmd := range []string{"thread start --provider pi/llama/3 x", "-p --provider pi/llama/3 x"} {
		proc := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op != host.Send || q.Submit.Provider != "pi" || q.Submit.Model != "llama/3" {
				t.Fatal(q)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		})
		if n, _, log := client(t, proc, "", false, strings.Fields(cmd)...); n != 0 {
			t.Fatal(cmd, log)
		}
	}
}
func TestBadComparisonResponseNeverLaunches(t *testing.T) {
	for i := range 8 {
		sends := make(chan struct{}, 2)
		fn := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op != host.Compare {
				sends <- struct{}{}
				return host.Response{}, errors.New("unexpected send")
			}
			v := &usecase.Comparison{Key: q.Submit.Key, Base: "sha", Members: []usecase.Member{
				{Key: q.Submit.Key + "-1", Provider: "a", Model: "m"},
				{Key: q.Submit.Key + "-2", Provider: "b", Model: "n"},
			}}
			switch i {
			case 0:
				return host.Response{}, errors.New("no Git")
			case 1:
				v = nil
			case 2:
				v.Key = "other"
			case 3:
				v.Base = ""
			case 4:
				v.Members = nil
			case 5:
				v.Members[1].Provider = "third"
			case 6:
				v.Members[1].Model = "different"
			case 7:
				v.Members[1].Key = v.Members[0].Key
			}
			return host.Response{Comparison: v}, nil
		})
		n, out, log := client(t, fn, "", false, "-p", "--provider", "a", "--provider", "b/n", "message")
		want := "could not verify comparison plan"
		if i == 0 {
			want = "no Git"
		}
		if n != 1 || out != "" || len(sends) != 0 || !strings.Contains(log, want) {
			t.Errorf("case %d exit %d sends %d stdout %q log %q", i, n, len(sends), out, log)
		}
	}
}

func TestComparisonOutputAndNonInteractiveCalls(t *testing.T) {
	for _, last := range []string{"error", "empty", "failed", "interrupted", "detach", "json", "ok"} {
		args := "thread start --request-id group --provider a --provider b --verbose "
		if last == "detach" {
			args += "--detach "
		}
		if last == "json" {
			args += "--json "
		}
		api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			if q.Op == host.Compare {
				if q.Detach || q.Submit.Text != "message" || strings.Join(q.Choices, ",") != "a,b" {
					t.Error(q)
				}
				return host.Response{Comparison: &usecase.Comparison{Key: q.Submit.Key, Base: "sha", Members: []usecase.Member{{Key: "group-1", Provider: "a", Model: "m"}, {Key: "group-2", Provider: "b", Model: "n"}}}}, nil
			}
			c := q.Submit
			if q.Op != host.Send || !c.Worktree || c.Base != "sha" || c.Text != "message" || h.Input != nil || h.Confirm != nil || q.Detach != (last == "detach") {
				t.Error(q)
			}
			if h.Details != (last != "json" && last != "detach") || (h.Activity != nil) != h.Details {
				t.Error(last, h)
			}
			if last != "json" {
				h.Started(c.Key, c.Key)
				if !q.Detach {
					h.Activity(activity.Event{Item: activity.Item{Kind: activity.Command, State: activity.Running, Number: 1}, Input: "look"})
					h.Activity(activity.Event{})
				}
			} else if h.Activity != nil || h.Started != nil {
				t.Error("side output in JSON")
			}
			if q.Detach {
				return host.Response{Accepted: &domain.Effect{Thread: c.Key, Key: c.Key}}, nil
			}
			turn := domain.Turn{Key: c.Key, Status: domain.Completed}
			turn.At.Thread = c.Key
			turn.Reply.Text = "answer-" + c.Provider
			if c.Provider == "b" {
				switch last {
				case "error", "json":
					return host.Response{}, errors.New("offline")
				case "empty":
					return host.Response{}, nil
				case "failed":
					turn.Status = domain.Failed
				case "interrupted":
					turn.Status = domain.Interrupted
				}
			}
			return host.Response{Outcome: &usecase.Outcome{Turn: turn}}, nil
		})
		n, out, log := client(t, api, "", false, strings.Fields(args+"message")...)
		want := 1
		switch last {
		case "detach", "ok":
			want = 0
		case "interrupted":
			want = 130
		}
		if n != want {
			t.Fatal(last, n, out, log)
		}
		switch last {
		case "json":
			var v comparisonResult
			if err := json.Unmarshal([]byte(out), &v); err != nil || len(v.Members) != 2 || v.Members[1].Failure != "offline" || v.Members[0].Outcome.Turn.Reply.Text != "answer-a" || log != "" {
				t.Fatal(out, log)
			}
		case "detach":
			if out != "[group-1] accepted  request=group-1\n[group-2] accepted  request=group-2\n" || strings.Count(log, "started") != 2 {
				t.Fatal(out, log)
			}
		default:
			includes(t, log, "Compare group  base sha  (2 targets)", "[group-1]   #1 Command  running  look", "[group-2]   #1 Command  running  look")
			if last == "error" {
				includes(t, log, "[group-2] offline")
			}
			if !strings.HasPrefix(out, "[group-1] a/m\nanswer-a\n") || last == "ok" && out != "[group-1] a/m\nanswer-a\n[group-2] b/n\nanswer-b\n" {
				t.Fatal(last, out, log)
			}
		}
	}
}
