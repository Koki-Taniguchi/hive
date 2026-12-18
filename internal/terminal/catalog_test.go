package terminal

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestCatalogArguments(t *testing.T) {
	for _, bad := range []string{
		"thread search", "thread search a b", "thread list --exact", "thread rename t", "thread archive t x",
		"thread snooze t", "thread retitle", "thread pin", "thread undo-state t t", "thread search --state all x",
	} {
		if _, _, err := parse(strings.NewReader(""), strings.Fields(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestInteractiveOrganization(t *testing.T) {
	var ops []string
	selected := domain.Thread{ID: "id"}
	selected.Project = testProject
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Context:
			return host.Response{Timeline: &usecase.Timeline{Thread: selected}}, nil
		case host.List:
			if q.Query.State == "all" {
				return host.Response{Threads: []domain.Thread{selected}}, nil
			}
			ops = append(ops, "list "+q.Query.State+q.Query.Text)
		case host.Organize:
			if q.Thread != "id" {
				t.Fatal(q)
			}
			ops = append(ops, strings.TrimSpace(q.Edit.Action+" "+q.Edit.Value))
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	script := "/pin\n/search\n/resume id\n/rename\n/archive wrong\n/rename API 調査\n/retitle\n/pin\n/threads pinned\n/unpin\n/snooze 1h\n/settle\n/archive\n/undo-state\n/restore\n/search user input\n/quit\n"
	code, _, logs := client(t, api, script, true)
	want := []string{"rename API 調査", "retitle", "pin", "list pinned", "unpin", "snooze 1h", "settle", "archive", "undo-state", "restore", "list user input"}
	if code != 0 || !slices.Equal(ops, want) || strings.Count(logs, "Open a thread and check arguments") != 3 || !strings.Contains(logs, "/search <query>") {
		t.Fatal(ops, code, logs)
	}
}
