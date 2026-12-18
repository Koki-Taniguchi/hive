package terminal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestOnlyForegroundMentionsMayDelegate(t *testing.T) {
	dir := testProject
	parent := domain.Thread{ID: "root", Project: dir}
	child := domain.Thread{ID: "child", DelegatedBy: "run", Parent: "root", Project: dir, Updated: time.Now()}
	count := 0
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{child, parent}}, nil
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: child}}, nil
		case host.Send:
			count++
			if (count == 1) != q.Submit.Delegate {
				t.Fatal(count, q.Submit)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	if got := choices([]domain.Thread{child, parent}, launch{last: true, dir: dir}); len(got) != 1 || got[0] != parent {
		t.Fatal(got)
	}
	n, out, log := client(t, api, "/threads\n/resume child\nask @claude to help\n/bg ask @codex\n/exit\n", true)
	if n != 0 || !strings.Contains(out, "Delegated by root") || !strings.Contains(out, "↳ root") {
		t.Fatal(n, out, log)
	}
	if n, _, _ := client(t, api, "ask @claude", false, "-p"); n != 0 || count != 3 {
		t.Fatal(n, count)
	}
}
