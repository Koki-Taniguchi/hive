package terminal

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestSteerCLI(t *testing.T) {
	for _, tc := range []struct {
		delivery agent.Delivery
		exit     int
	}{
		{agent.Accepted, 0}, {agent.Queued, 0}, {agent.Rejected, 1}, {agent.Unknown, 1}, {agent.Pending, 1},
	} {
		api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op != host.Steer || q.Key != "run" || q.Submit != (usecase.Submit{Thread: "thread", Key: "s", Text: "body\n"}) {
				t.Fatal(q)
			}
			return host.Response{Steered: &host.SteerResult{Thread: "thread", Run: "run", Key: "s", Delivery: tc.delivery}}, nil
		})
		n, out, logs := client(t, api, "body\n", false, "thread", "steer", "--json", "--steer-id", "s", "thread", "run", "-")
		if n != tc.exit || !strings.Contains(out, `"delivery":"`+string(tc.delivery)+`"`) || logs != "" {
			t.Fatal(n, out, logs)
		}
	}
	for _, s := range []string{"thread steer t text", "thread steer --detach t r hi", "thread status t x"} {
		if _, _, err := parse(strings.NewReader(""), strings.Fields(s)); err == nil {
			t.Fatal(s)
		}
	}
	q, _, err := parse(strings.NewReader(""), []string{"thread", "steer", "t", "r", "hi"})
	if err != nil || len(q.Submit.Key) != 32 {
		t.Fatal(q, err)
	}
}

func TestStatusAndSteerRendering(t *testing.T) {
	api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Status || q.Thread != "t" {
			t.Fatal(q)
		}
		return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: "t", Active: "r"}, Waiting: 2, Paused: true, CanSteer: true}}, nil
	})
	n, out, _ := client(t, api, "", false, "thread", "status", "--json", "t")
	if n != 0 || !strings.Contains(out, `"can_steer":true`) || !strings.Contains(out, `"waiting":2`) {
		t.Fatal(n, out)
	}
	n, out, _ = client(t, api, "", false, "thread", "status", "t")
	if n != 0 || !strings.Contains(out, "request=r") || !strings.Contains(out, "(steerable)") || !strings.Contains(out, "queued 2 (paused)") {
		t.Fatal(n, out)
	}
	var text bytes.Buffer
	c := Client{Out: &text}
	c.render(host.Status, host.Response{Status: &usecase.ThreadStatus{Once: true}}, "")
	c.render(host.Show, host.Response{Timeline: &usecase.Timeline{Turns: []domain.Turn{{Steers: []domain.Steer{{Key: "key", Delivery: agent.Unknown, Text: "line\n\x1b[31m"}}}}}}, "")
	if !strings.Contains(text.String(), "next only") || !strings.Contains(text.String(), `steer key [unknown] line\n`) || strings.ContainsRune(text.String(), '\x1b') {
		t.Fatal(text.String())
	}
}

func TestBusyModeUsesExactObservedRun(t *testing.T) {
	var actions []string
	selected := domain.Thread{ID: "t"}
	selected.Project = testProject
	probes := 0
	api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{selected}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: selected}}, nil
		case host.Usage:
			return host.Response{}, nil
		case host.Status:
			probes++
			if probes == 4 {
				return host.Response{}, errors.New("no status")
			}
			v := &usecase.ThreadStatus{Thread: domain.Thread{ID: "t", Active: "run"}, CanSteer: probes != 3}
			if probes == 5 {
				v.Thread.Active = ""
			}
			return host.Response{Status: v}, nil
		case host.Steer, host.Enqueue, host.Send:
			actions = append(actions, string(q.Op)+" "+q.Key+" "+q.Submit.Text)
			if q.Submit.Thread != "t" || len(q.Submit.Key) != 32 {
				t.Fatal(q)
			}
			switch q.Op {
			case host.Steer:
				return host.Response{Steered: &host.SteerResult{Thread: "t", Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
			case host.Enqueue:
				return queuedFor(q), nil
			default:
				if q.Detach {
					return host.Response{Accepted: &domain.Effect{Thread: "t", Key: q.Submit.Key}}, nil
				}
				return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Target: selected.Target}}), nil
			}
		}
		t.Fatal(q)
		return host.Response{}, nil
	})
	input := "/steer\n/busy bad\n/resume t\n/busy queue\nlater\n/busy steer\nright now\nunsupported\nlost\nidle\n/steer r explicit\n/bg background\n/busy reject\n/status\n/quit\n"
	n, out, logs := client(t, api, input, true)
	want := []string{"enqueue  later", "steer run right now", "send  idle", "steer r explicit", "send  background"}
	if n != 0 || !slices.Equal(actions, want) || probes != 6 || !strings.Contains(out, "busy=steer") || !strings.Contains(out, "accepted") {
		t.Fatal(n, actions, probes, out, logs)
	}
	for _, msg := range []string{"open a thread", "/busy reject", "cannot be steered", "no status"} {
		if !strings.Contains(logs, msg) {
			t.Fatal(logs)
		}
	}
}
