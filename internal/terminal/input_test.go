package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestOversizedResponseDoesNotSubmitItsTail(t *testing.T) {
	for _, kind := range []string{"approval", "question"} {
		t.Run(kind, func(t *testing.T) {
			var sent []string
			api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				sent = append(sent, q.Submit.Text)
				if len(sent) == 1 {
					if kind == "approval" {
						if h.Confirm(ctx, agent.Approval{Action: "change", Run: "r", Feedback: true}) != (agent.Decision{}) {
							t.Fatal("accepted oversized approval")
						}
					} else if h.Input(ctx, agent.Question{Origin: "local", Run: "r", Text: "choose", Freeform: true}) != nil {
						t.Fatal("answered oversized question")
					}
				}
				return answerFor(q, domain.Turn{Status: domain.Completed}), nil
			})
			script := "start\n" + strings.Repeat("x", 118*4096) + "tail\n/exit\n"
			code, _, _ := client(t, api, script, true)
			if code != 0 || len(sent) != 1 || sent[0] != "start" {
				t.Fatalf("code=%d, sent %q", code, sent)
			}
		})
	}
}
