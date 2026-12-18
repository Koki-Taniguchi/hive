package terminal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestResumeInProgressIsReadOnly(t *testing.T) {
	dir := testProject
	started := domain.Thread{ID: "one", Active: "req", Project: dir, Epoch: 1, Head: 1, Target: policy.Target{Provider: "pi"}}
	turn := domain.Turn{Key: "req", At: policy.Anchor{Thread: "one", Project: dir, Epoch: 1, Target: started.Target}, Prompt: "hello\x1b", Status: domain.Running}
	mode := ""
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{started}}, nil
		case host.Context:
			v, p := usecase.Timeline{Thread: started}, turn
			switch mode {
			case "foreign":
				p.At.Thread = "foreign"
			case "wrong":
				p.Key = "next"
			case "absent":
				return host.Response{Timeline: &v}, nil
			case "finished", "next":
				v.Thread.Active = ""
				if mode == "next" {
					p.Key = "next"
				}
				p.Status = domain.Completed
				p.Reply.Text = "finished"
				v.Turns = []domain.Turn{p}
				return host.Response{Timeline: &v}, nil
			}
			return host.Response{Timeline: &v, Pending: &p}, nil
		case host.Follow:
			if q.Key != "req" || q.Thread != "one" || h.Confirm != nil || q.Detach || q.Submit.Text != "" {
				t.Fatal(q)
			}
			if mode == "cancel" {
				return host.Response{}, context.Canceled
			}
			if h.Text != nil {
				h.Text("answer")
				h.Text("!")
			}
			p := turn
			p.Status = domain.Completed
			p.Reply = agent.Result{Text: "answer!"}
			return host.Response{Outcome: &usecase.Outcome{Turn: p}}, nil
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	for _, args := range [][]string{{"-c"}, {"--resume", "one"}, {}} {
		input := "/exit\n"
		if len(args) == 0 {
			input = "/resume one\n" + input
		}
		code, out, log := client(t, api, input, true, args...)
		if code != 0 || strings.ContainsAny(out, "\x1b") || strings.Count(out, "answer!") != 1 || !strings.Contains(out, "hello�") || strings.Contains(out, "未送信") || !strings.Contains(log, "completed") {
			t.Fatal(args, code, out, log)
		}
	}
	if code, out, _ := client(t, api, "", false, "thread", "follow", "--json", "one", "req"); code != 0 || !json.Valid([]byte(out)) || !strings.Contains(out, "answer!") {
		t.Fatal(code, out)
	}
	if code, _, _ := client(t, api, "", false, "thread", "follow", "one"); code == 0 {
		t.Fatal("missing key")
	}
	for _, m := range []string{"foreign", "wrong", "cancel", "next", "absent", "finished"} {
		mode = m
		code, out, log := client(t, api, "/exit\n", true, "-c")
		if (code == 0) != (m == "absent" || m == "finished") || m == "cancel" && code != 130 || m == "absent" && !strings.Contains(out, "originating terminal") || m == "finished" && !strings.Contains(out, "finished") {
			t.Fatal(m, code, out, log)
		}
	}
}
