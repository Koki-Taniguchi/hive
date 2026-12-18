package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestApprovalDiffIsBoundedByVisibleMargins(t *testing.T) {
	for _, reply := range []string{"yes", "no", "YES", ""} {
		api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			decision := h.Confirm(ctx, agent.Approval{Run: "run", Action: agent.FileChangeAction, Details: "edit \"file\"\n-old\n+new\n\x1b[2J\u202e"})
			if decision.Allow != (reply == "yes") {
				t.Fatal(reply, decision)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		})
		code, _, logs := client(t, api, "check\n"+reply+"\n/exit\n", true)
		if code != 0 || strings.ContainsAny(logs, "\x1b\u202e") || !strings.Contains(logs, "│ edit \"file\"\n│ -old\n│ +new\n│ �[2J�\nType \"yes\" to allow once") {
			t.Fatal(code, logs)
		}
	}
}
