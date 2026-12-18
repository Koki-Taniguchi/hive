package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func askSample(key string) agent.Question {
	return agent.Question{Run: key, Origin: "claude", Text: "choose", Multiple: true, Options: []agent.Option{{Label: "quoted"}, {Label: "exact"}}}
}

func TestQuestionsScopedToSendingClient(t *testing.T) {
	for _, mode := range []string{"ok", "other", "nil", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			ctx, r := setup(t, func(ctx context.Context, v agent.Request, h agent.Hooks) (agent.Result, error) {
				if h.Answer(askSample("elsewhere")) != nil {
					t.Error("wrong run")
				}
				if h.Input(agent.Question{Run: v.Key}) != nil {
					t.Error("empty question")
				}
				got := h.Answer(askSample(v.Key))
				if mode == "ok" && !slices.Equal(got, []string{"exact", "quoted"}) || mode != "ok" && got != nil {
					t.Error("unexpected answer", got)
				}
				return agent.Result{}, nil
			})
			events := host.Events{Confirm: func(context.Context, agent.Approval) agent.Decision { t.Error("approval"); return agent.Decision{} }}
			count := 0
			if mode != "nil" {
				events.Input = func(ctx context.Context, q agent.Question) []string {
					count++
					if q.Run != "owner" || q.Origin != "claude" || !q.Multiple {
						t.Error(q)
					}
					if mode == "other" {
						return []string{"unknown"}
					}
					if mode == "stopped" {
						if _, err := r.Call(ctx, host.Request{Op: host.Stop, Key: "owner", Thread: "owner"}, host.Events{}); err != nil {
							t.Error(err)
						}
					}
					return []string{"exact", "quoted"}
				}
			}
			_, err := r.Call(ctx, start("owner"), events)
			if mode != "stopped" && err != nil || mode != "nil" && count != 1 || mode == "nil" && count != 0 {
				t.Fatal(err, count)
			}
		})
	}
}

func TestQuestionRepliesCannotGrantTools(t *testing.T) {
	done := make(chan bool, 1)
	ctx, r := setup(t, func(ctx context.Context, v agent.Request, h agent.Hooks) (agent.Result, error) {
		input := h.Answer(askSample(v.Key))
		granted := h.Ask(v.Key, "foo", "bar")
		done <- input != nil || granted
		return agent.Result{}, nil
	})
	c, err := r.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	enc := json.NewEncoder(c)
	if err := enc.Encode(command{Version: version, Token: r.token, Request: start("ask")}); err != nil {
		t.Fatal(err)
	}
	in := bufio.NewScanner(c)
	if !in.Scan() {
		t.Fatal(in.Err())
	}
	last := ""
	for _, question := range []bool{true, false} {
		var f frame
		if !in.Scan() || json.Unmarshal(in.Bytes(), &f) != nil || f.Nonce == "" || f.Nonce == last || (f.Question != nil) != question || (f.Ask != nil) == question {
			t.Fatal("unexpected frame", f, in.Err())
		}
		last = f.Nonce
		if err := enc.Encode(answer{Nonce: last, Allow: true, Values: []string{"exact"}}); err != nil {
			t.Fatal(err)
		}
	}
	if !in.Scan() || <-done {
		t.Fatal("crossed replies", in.Err())
	}
}
