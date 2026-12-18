package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestOnlyExplicitYesAllowsClaudeTool(t *testing.T) {
	for _, line := range []string{"yes", "no", "", "確認だけして", "yes ", "YES"} {
		api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			v := h.Confirm(ctx, agent.Approval{Run: "test", Feedback: true, Action: "claude Edit"})
			want := line
			if line == "no" || line == "yes" {
				want = ""
			}
			if v.Allow != (line == "yes") || v.Message != want {
				t.Fatal(v, line)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		})
		if n, _, log := client(t, api, "do it\n"+line+"\n/exit\n", true); n != 0 || !strings.Contains(log, "as feedback") {
			t.Fatal(n, log)
		}
	}
}
