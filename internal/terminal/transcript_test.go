package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestBackgroundTranscript(t *testing.T) {
	var out, logs bytes.Buffer
	script := strings.Join([]string{
		"", "/help all", "/model", "2", "/model little", "/memory bad", "/memory list",
		"/bg question", "/threads", "/history", "/stop running", "/clear", "/usage", "/bad", "/resume unknown", "",
	}, "\n")
	dir := testProject
	target := policy.Target{Provider: "claude", Model: "little"}
	th := domain.Thread{Active: "running", Epoch: 2, Target: target, Project: dir}
	var ops []host.Op
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		if q.Period != "" {
			return host.Response{Report: &meter.Report{Period: q.Period}}, nil
		}
		ops = append(ops, q.Op)
		switch q.Op {
		case host.Models:
			v := models.Build(q.Provider, models.Snapshot{}, nil)
			return host.Response{Models: &v}, nil
		case host.Send:
			if !q.Detach || q.Submit.Text != "question" || q.Submit.Model != "little" || q.Submit.Provider != "claude" {
				t.Fatal(q)
			}
			th.ID = q.Submit.Key
			return host.Response{Accepted: &domain.Effect{Thread: th.ID, Key: q.Submit.Key}}, nil
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Show:
			if q.Thread != th.ID {
				t.Fatal(q)
			}
			return host.Response{Timeline: &usecase.Timeline{Thread: th, Turns: []domain.Turn{
				{At: policy.Anchor{Target: target, Epoch: 1}, Prompt: "do it", Reply: agent.Result{Text: "partial"}, Status: domain.Failed, Failure: "failed"},
			}}}, nil
		case host.Notes:
			return host.Response{Memory: &domain.Memory{Project: q.Project, Notes: map[string]string{"note": "hello"}}}, nil
		case host.Usage:
			return host.Response{Usage: []usecase.Observation{{Target: target, Thread: th.ID}}}, nil
		case host.Clear, host.Stop:
			if q.Thread != th.ID || q.Op == host.Stop && q.Key != "running" {
				t.Fatal(q)
			}
		}
		return host.Response{}, nil
	})
	c := Client{Projects: fixtureProjects{}, API: api, In: strings.NewReader(script), Interactive: true, Out: &out, Err: &logs}
	if n := c.Run(t.Context(), []string{dir}); n != 0 || len(ops) != 8 {
		t.Fatal(n, ops, logs.String())
	}
	for _, msg := range []string{"/threads", "[note] hello", "accepted", "running request=running", "claude/little", "Session 1", "partial", "failed", "Session 2 (no turns yet)", "Stop requested", "history preserved", "quota not fetched"} {
		if !strings.Contains(out.String(), msg) {
			t.Fatal(msg, out.String())
		}
	}
	for _, msg := range []string{"/memory on", "Unknown command", "no conversations to resume"} {
		if !strings.Contains(logs.String(), msg) {
			t.Fatal(msg, logs.String())
		}
	}
}
func TestPayloadAndEmptyStates(t *testing.T) {
	var out bytes.Buffer
	c := Client{Out: &out, Err: &out}
	c.render(host.List, host.Response{}, "")
	c.render(host.Usage, host.Response{}, "")
	c.render(host.EditNote, host.Response{}, "")
	c.render(host.Send, host.Response{Outcome: &usecase.Outcome{Replayed: true, Turn: domain.Turn{Omitted: 3, Failure: "error", Reply: agent.Result{Text: "final"}}}}, "partial")
	c.render(host.Send, host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{Omitted: 1, Excerpt: true}}}, "")
	for _, s := range []string{"Excerpted prior turns", "No threads", "No usage records yet", "Updated", "Final response", "final", "replay", "Omitted 3 prior turns", "error"} {
		if !strings.Contains(out.String(), s) {
			t.Fatal(s, out.String())
		}
	}
	for _, tt := range []struct {
		op   host.Op
		r    host.Response
		want string
	}{
		{host.Send, host.Response{Accepted: &domain.Effect{Thread: "a", Key: "b"}}, `"accepted"`},
		{host.List, host.Response{}, "[]"},
		{host.List, host.Response{Threads: []domain.Thread{{ID: "one"}}}, `"id":"one"`},
		{host.Show, host.Response{Timeline: &usecase.Timeline{}}, `"turns"`},
		{host.Notes, host.Response{Memory: &domain.Memory{Project: "dir"}}, `"project":"dir"`},
		{host.Usage, host.Response{}, "[]"},
		{host.Usage, host.Response{Usage: []usecase.Observation{{Key: "k"}}}, `"key":"k"`},
		{host.Clear, host.Response{}, `"ok":true`},
	} {
		b, err := json.Marshal(payload(tt.op, tt.r))
		if err != nil || !strings.Contains(string(b), tt.want) {
			t.Fatal(tt.op, string(b), err)
		}
	}
}

func TestInputFailures(t *testing.T) {
	big := strings.Repeat("x", 4*120000+1)
	for _, input := range []io.Reader{iotest.ErrReader(io.ErrClosedPipe), strings.NewReader(big), strings.NewReader("\xff")} {
		if _, err := content(input, "-"); err == nil {
			t.Fatal("accepted invalid stdin")
		}
	}
	if code, _, _ := client(t, nil, "", false); code == 0 {
		t.Fatal("noninteractive without explicit command")
	}
	if code, _, _ := client(t, nil, big, true); code == 0 {
		t.Fatal("oversized line accepted")
	}
	file := "/file"
	for _, args := range [][]string{{"thread", "start", file, "hi"}, {"memory", "list", "--project", file + "absent"}} {
		if code, _, _ := client(t, nil, "", false, args...); code == 0 {
			t.Fatal(args)
		}
	}
	api := fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{}, context.Canceled
	})
	if code, _, _ := client(t, api, "", false, "thread", "list"); code != 130 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pipe, w := io.Pipe()
	defer pipe.Close()
	defer w.Close()
	in := lineinput.New(pipe, io.Discard)
	if _, err := in.ReadLine(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c := Client{Projects: fixtureProjects{}, API: api, Out: io.Discard, Err: io.Discard}
	if err := c.repl(ctx, launch{dir: "/"}, in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestRenderImportedText(t *testing.T) {
	var out bytes.Buffer
	c := Client{Out: &out}
	c.render(host.Context, host.Response{Timeline: &usecase.Timeline{Thread: domain.Thread{ID: "abc", Import: domain.ImportState{Provider: "codex", Read: 201, Omitted: 1}}, Turns: []domain.Turn{
		{Route: policy.Imported, Key: "one", Prompt: "/clear\x1b"},
		{Route: policy.Imported, Key: "two", Reply: agent.Result{Text: "reply"}},
	}}}, "")
	got := out.String()
	if strings.Contains(got, "\x1b") || strings.Count(got, "› ") != 1 || !strings.Contains(got, "Imported 200 turns from codex (1 omitted)") || !strings.Contains(got, "/clear") || !strings.Contains(got, "reply") {
		t.Fatal(got)
	}
}
