package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestMemoryFlags(t *testing.T) {
	for _, cmd := range []string{"memory set --if-revision -1 a x", "memory undo --project . --global", "memory show", "memory search --if-revision 1 name", "memory list --project /no/such/hive/dir", "memory undo x"} {
		if _, _, err := parse(strings.NewReader(""), strings.Fields(cmd)); err == nil {
			t.Fatal(cmd)
		}
	}
	q, _, err := parse(strings.NewReader("content"), strings.Fields("memory set --if-revision 0 --global key -"))
	if err != nil || q.Project != domain.GlobalMemory || q.Expected == nil || *q.Expected != 0 || *q.Value != "content" {
		t.Fatal(q, err)
	}
	q, _, err = parse(nil, strings.Fields("thread send --memory --global-memory id msg"))
	if err != nil || !q.Submit.IncludeMemory || !q.Submit.IncludeGlobal {
		t.Fatal(q, err)
	}
	for _, op := range []string{"show", "search", "undo"} {
		args := []string{"memory", op, "--global"}
		if op != "undo" {
			args = append(args, "text")
		}
		q, _, err = parse(nil, args)
		if err != nil || q.Project != domain.GlobalMemory || q.Undo != (op == "undo") || (q.Match == "text") != (op == "search") || (q.Name == "text") != (op == "show") {
			t.Fatal(q, err)
		}
	}
}

func TestInteractiveMemory(t *testing.T) {
	var edits, reads, runs int
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			runs++
			if (runs == 1) != q.Submit.IncludeGlobal || q.Submit.IncludeMemory {
				t.Fatal(q)
			}
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		case host.EditNote:
			edits++
			if q.Project != domain.GlobalMemory || (edits == 3) != q.Undo || (edits == 1 && *q.Value != "text value") {
				t.Fatal(q)
			}
		case host.Notes:
			reads++
			if (reads == 1) != (q.Project == domain.GlobalMemory) {
				t.Fatal(q)
			}
			return host.Response{Memory: &domain.Memory{Project: q.Project, Notes: map[string]string{"memo": "value", "local": "x"}, Authors: map[string]domain.Author{"memo": {Provider: "a", Thread: "t", Run: "r"}, "local": {}}}}, nil
		default:
			t.Fatal(q)
		}
		return host.Response{}, nil
	})
	cmd := "/global-memory on\n/global-memory set name text value\n/global-memory show name\n/global-memory remove name\n/global-memory undo\n/memory list\n/memory search name\n/memory set invalid\nhi\n/new\nhello\n/quit\n"
	code, out, errout := client(t, api, cmd, true)
	if code != 0 || !strings.Contains(out, "a thread=t run=r") || !strings.Contains(out, "user") || !strings.Contains(errout, "/memory") || runs != 2 || reads != 3 || edits != 3 {
		t.Fatal(code, out, errout, runs, reads, edits)
	}
}
