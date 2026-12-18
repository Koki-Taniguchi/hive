package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestQueueCommands(t *testing.T) {
	for _, prefix := range []string{"queue add", "thread send --queue"} {
		args := strings.Fields(prefix + " --json --model m --provider claude --memory --handoff --history-budget 1024 --request-id q a -")
		q, machine, err := parse(strings.NewReader("line one\nline two"), args)
		want := usecase.Submit{Key: "q", Thread: "a", Provider: "claude", Model: "m", Text: "line one\nline two", IncludeMemory: true, ForceHandoff: true, HistoryBudget: 1024}
		if err != nil || !machine || q.Op != host.Enqueue || q.Detach || q.Submit != want {
			t.Fatal(q, machine, err)
		}
	}
	for _, tc := range []struct{ line, key, text string }{
		{"pause a", "", ""}, {"resume a", "", ""}, {"now a key", "key", ""}, {"cancel a x", "x", ""}, {"edit a x -", "x", "本文\n"},
	} {
		q, _, err := parse(strings.NewReader("本文\n"), strings.Fields("queue "+tc.line))
		if err != nil || q.Thread != "a" || q.Op != host.ChangeQueue ||
			q.Change != (usecase.QueueChange{Action: strings.Fields(tc.line)[0], Key: tc.key, Text: tc.text}) {
			t.Fatal(tc, q, err)
		}
	}
	for _, bad := range []string{"queue", "queue unknown", "queue list a b", "queue cancel a", "queue edit a x", "queue resume", "queue now a", "queue add --detach a b", "thread start --queue text", "thread send --detach --queue a b"} {
		if _, _, err := parse(strings.NewReader(""), strings.Fields(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestQueueCLIOutput(t *testing.T) {
	item := usecase.Submit{Key: "key", Thread: "t", Text: "line\n\x1b]52;\a"}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Enqueue:
			return queuedFor(q), nil
		case host.Queue:
			return host.Response{Queue: &usecase.QueueView{Thread: q.Thread, Paused: true, Items: []usecase.Submit{item}}}, nil
		}
		return host.Response{}, nil
	})
	for _, tc := range []struct{ line, part string }{
		{"queue add --json t text", `"waiting":true`}, {"queue list --json t", `"items":[`},
		{"queue cancel --json t key", `"ok":true`}, {"queue list t", `request=key  line\n`},
		{"thread send --queue t hello", "queued"},
	} {
		n, out, logs := client(t, api, "", false, strings.Fields(tc.line)...)
		if n != 0 || logs != "" || !strings.Contains(out, tc.part) || strings.ContainsAny(out, "\x1b\a") ||
			strings.Contains(tc.line, "--json") && !json.Valid([]byte(out)) {
			t.Fatal(n, out, logs)
		}
	}
	var out bytes.Buffer
	c := Client{Out: &out}
	for _, v := range []usecase.EnqueueResult{{}, {Waiting: true, Paused: true}, {Waiting: true, Replayed: true}} {
		c.render(host.Enqueue, host.Response{Enqueued: &v}, "")
	}
	for _, v := range []usecase.QueueView{{}, {Items: []usecase.Submit{item}}, {Items: []usecase.Submit{item}, Once: true}} {
		c.render(host.Queue, host.Response{Queue: &v}, "")
	}
	for _, label := range []string{"accepted", "paused", "already queued", "queue is empty", "active", "running head only"} {
		if !strings.Contains(out.String(), label) {
			t.Fatal(label, out.String())
		}
	}
}

func TestInteractiveQueue(t *testing.T) {
	var got []string
	selected := domain.Thread{ID: "t", Target: policy.Target{Provider: "pi", Model: "m"}}
	selected.Project = testProject
	api := fakeAPI(func(ctx context.Context, q host.Request, e host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{selected}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: selected}}, nil
		case host.Enqueue:
			if q.Submit.Thread != "t" || q.Submit.Provider != "pi" || q.Submit.Model != "m" || !q.Submit.IncludeMemory || len(q.Submit.Key) != 32 {
				t.Fatal(q)
			}
			got = append(got, "add "+q.Submit.Text)
			return queuedFor(q), nil
		case host.Queue:
			got = append(got, "list "+q.Thread)
			return host.Response{Queue: &usecase.QueueView{Thread: q.Thread}}, nil
		case host.ChangeQueue:
			got = append(got, strings.TrimSpace(q.Change.Action+" "+q.Change.Key+" "+q.Change.Text))
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	input := "/queue\n/resume t\n/memory on\n/queue\n/queue add please check\n/queue pause\n/queue edit q revised text\n/queue now q\n/queue resume\n/queue cancel q\n/queue edit\n/quit\n"
	n, _, logs := client(t, api, input, true)
	want := []string{"list t", "add please check", "pause", "edit q revised text", "now q", "resume", "cancel q"}
	if n != 0 || !slices.Equal(got, want) || !strings.Contains(logs, "open a thread first") || !strings.Contains(logs, "invalid /queue arguments") {
		t.Fatal(n, got, logs)
	}
}
