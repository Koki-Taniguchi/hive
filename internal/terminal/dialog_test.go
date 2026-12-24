package terminal

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestClearAndResumeDoNotRewriteParent(t *testing.T) {
	dir := testProject
	old := domain.Thread{ID: "original", Project: dir, Target: policy.Target{Provider: "claude", Model: "opus"}}
	var requests []usecase.Submit
	var usage []string
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		switch q.Op {
		case host.List:
			return host.Response{Threads: []domain.Thread{old}}, nil
		case host.Context:
			if q.Thread != old.ID {
				t.Fatal(q)
			}
			return host.Response{Timeline: &usecase.Timeline{Thread: old}}, nil
		case host.Send:
			requests = append(requests, q.Submit)
			return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Target: old.Target}}), nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: old}}, nil
		case host.Usage:
			if q.Period != "" {
				return host.Response{Report: &meter.Report{Period: q.Period}}, nil
			}
			usage = append(usage, q.Thread)
			if len(usage) == 2 {
				return host.Response{}, errors.New("usage unavailable")
			}
			return host.Response{}, nil
		}
		t.Fatal("unexpected action", q)
		return host.Response{}, nil
	})
	line := "/status\n/resume\n1\n/status\n/usage --all\n/usage bad\n/clear wrong\n/clear\n/clear\none\n/resume --all\n1\ntwo\n/resume original\n/fork\nthree\n/exit\n"
	code, out, logs := client(t, api, line, true, "--no-memory")
	if code != 0 || len(requests) != 3 || len(usage) != 3 || usage[1] != "original" || usage[2] != "" || !strings.Contains(logs, "usage unavailable") || !strings.Contains(logs, "takes no arguments") || !strings.Contains(out, "Workspace") || strings.Contains(out, "\x1b") {
		t.Fatal(requests, usage, out, logs)
	}
	for i, s := range requests {
		if !s.SkipMemory || (i == 1) != (s.Thread == old.ID) || (i == 0) != s.WorkspaceOnly || (i != 1) != (s.Parent == old.ID) || s.Provider != "claude" {
			t.Fatal(i, s)
		}
	}
}

func TestClearOutputAndModelSelection(t *testing.T) {
	for _, ansi := range []bool{false, true} {
		var b strings.Builder
		clearScreen(&b, ansi)
		if strings.HasPrefix(b.String(), "\033[2J\033[H") != ansi || !strings.Contains(b.String(), "/resume") {
			t.Fatal(ansi, b.String())
		}
	}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		v := models.Build(q.Provider, models.Snapshot{}, nil)
		return host.Response{Models: &v}, nil
	})
	c := Client{Out: io.Discard, Err: io.Discard, API: api}
	for _, tt := range []struct{ in, agent, model string }{{"1", "codex", "Default"}, {"2", "claude", "Default"}, {"3", "agy", "Default"}, {"4", "pi", "Default"}, {"", "pi", "abc"}, {"claude/opus", "claude", "opus"}, {"anthropic/model", "pi", "anthropic/model"}} {
		d := dialogue{provider: "pi", model: "abc"}
		_, err := c.chooseModel(t.Context(), &d, "", lineinput.New(strings.NewReader(tt.in+"\n"), io.Discard))
		if err != nil || d.provider != tt.agent || d.model != tt.model {
			t.Fatal(tt, d, err)
		}
	}
	if _, err := c.chooseModel(t.Context(), &dialogue{provider: "pi", model: "m"}, "", lineinput.New(iotest.ErrReader(io.ErrClosedPipe), io.Discard)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if code, _, err := client(t, api, "/model\n"+strings.Repeat("x", 500000), true); code != 1 || !strings.Contains(err, "too large") {
		t.Fatal(err)
	}
}
