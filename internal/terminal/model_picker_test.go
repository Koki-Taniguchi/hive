package terminal

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func modelMenu(n int) models.Catalog {
	s := models.Snapshot{At: time.Unix(200, 0)}
	for i := 1; i <= n; i++ {
		s.Options = append(s.Options, models.Option{ID: fmt.Sprintf("provider/%02d", i), Label: fmt.Sprintf("Model %02d", i)})
	}
	return models.Build("pi", s, nil)
}

func TestPickerRendersOneStablePage(t *testing.T) {
	v := modelMenu(2)
	v.Source = "bundled"
	var out strings.Builder
	c := Client{Out: &out}
	p, m, err := c.pickModel(t.Context(), v, "", answers(t, " 7 "))
	if err != nil || p != "pi" || m != "provider/02" {
		t.Fatal(p, m, err)
	}
	want := "Current  pi  Default\n1  Codex    2  Claude Code    3  Antigravity    4  Pi\npi  bundled\n 5  Default  Provider default\n 6  provider/01  Model 01\n 7  provider/02  Model 02\nNumber or model ID (blank to cancel) › "
	if out.String() != want {
		t.Fatalf("menu %q", out.String())
	}
}

func TestPickerChecksPagesAndChoiceBounds(t *testing.T) {
	for _, tc := range []struct {
		n               int
		lines           []string
		want            string
		pages, warnings int
	}{
		{9, []string{"14"}, "provider/09", 1, 0},
		{10, []string{"n", "15"}, "provider/10", 2, 0},
		{20, []string{"p", "n", "n", "n", "p", "16"}, "provider/11", 6, 0},
		{11, []string{"0", "17", strings.Repeat("9", 32), "5"}, "Default", 4, 3},
		{1, []string{"  acme/family/id "}, "acme/family/id", 1, 0},
	} {
		var out, log strings.Builder
		v := modelMenu(tc.n)
		c := Client{Out: &out, Err: &log}
		p, m, e := c.pickModel(t.Context(), v, "my-model", answers(t, tc.lines...))
		if p != "pi" || m != tc.want || e != nil || strings.Count(log.String(), "Enter a valid number or model ID") != tc.warnings || strings.Count(out.String(), "Number or model ID") != tc.pages {
			t.Fatal(tc, p, m, e, out.String(), log.String())
		}
		menu := out.String()
		if !strings.Contains(menu, "Current  pi  my-model\n") || strings.Contains(menu, "n next / p prev") != (tc.n >= 10) {
			t.Fatal(menu)
		}
		if tc.n == 20 && (strings.Count(menu, "14  provider/09") != 2 || strings.Count(menu, "15  provider/10") != 2 || strings.Count(menu, "25  provider/20") != 2) {
			t.Fatal(menu)
		}
	}
}

func TestModelCancelAndEndOfInputReturnNoSelection(t *testing.T) {
	v := modelMenu(12)
	for _, raw := range []string{"", " \n", "q\n", "\x1b\n"} {
		var out, log strings.Builder
		c := Client{Out: &out, Err: &log}
		p, m, err := c.pickModel(t.Context(), v, "", script(t, raw))
		if err != nil || p != "" || m != "" || log.Len() != 0 || strings.Count(out.String(), "Number or model ID") != 1 || !strings.Contains(out.String(), "14  provider/09") || strings.Contains(out.String(), "15  provider/10") {
			t.Fatal(raw, p, m, err, out.String(), log.String())
		}
	}
}

func TestCancelledModelRequestDoesNotWaitForAChoice(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log strings.Builder
	c := Client{Err: &log, API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		cancel()
		return host.Response{}, context.Canceled
	})}
	d := dialogue{provider: "codex", model: "before"}
	before := d
	if _, err := c.chooseModel(ctx, &d, "--refresh", nil); !errors.Is(err, context.Canceled) || d != before {
		t.Fatal(err, d)
	}
}

func TestModelChangeOnlyResetsPermissionsOnChangingCLI(t *testing.T) {
	var log strings.Builder
	c := Client{Err: &log, Capabilities: func(p string) agent.Capabilities { return agent.Capabilities{Plan: p == "codex" || p == "claude"} }}
	for _, tc := range []struct {
		arg             string
		plan            bool
		provider, model string
		access          permissionChoice
		warning         string
	}{
		{"same", false, "codex", "same", permissionChoice{next: policy.Auto}, ""},
		{"codex/next", false, "codex", "next", permissionChoice{next: policy.Auto}, ""},
		{"claude", false, "claude", "Default", permissionChoice{next: policy.Default}, ""},
		{"pi/my/provider/id", false, "pi", "my/provider/id", permissionChoice{next: policy.Default}, ""},
		{"claude/sonnet", true, "claude", "sonnet", permissionChoice{plan: true}, ""},
		{"agy", true, "codex", "before", permissionChoice{plan: true}, usecase.ErrPlanUnavailable.Error()},
		{"claude/", false, "codex", "before", permissionChoice{next: policy.Auto}, "/model ["},
		{"--other", false, "codex", "before", permissionChoice{next: policy.Auto}, "/model ["},
	} {
		log.Reset()
		d := dialogue{provider: "codex", model: "before", access: permissionChoice{next: policy.Auto}}
		if tc.plan {
			d.access = permissionChoice{plan: true}
		}
		if _, err := c.chooseModel(t.Context(), &d, tc.arg, nil); err != nil || d.provider != tc.provider || d.model != tc.model || d.access != tc.access || (log.Len() == 0) != (tc.warning == "") || !strings.Contains(log.String(), tc.warning) {
			t.Fatal(tc, d, log.String(), err)
		}
	}
}

func TestPickerDoesNotReadAStaleProjectOrChangeChoiceOnCancel(t *testing.T) {
	for _, tc := range []struct {
		arg, input string
		scratch    bool
	}{
		{"", "", false}, {"--refresh", "\n", true}, {"--refresh", "q\n", false}, {"", "\x1b\n", true},
	} {
		d := dialogue{dir: "/project", provider: "pi", model: "before", scratch: tc.scratch, access: permissionChoice{next: policy.Auto}}
		before := d
		var out strings.Builder
		calls := 0
		c := Client{Out: &out, Err: &out, API: fakeAPI(func(_ context.Context, q host.Request, h host.Events) (host.Response, error) {
			calls++
			project := "/project"
			if tc.scratch {
				project = ""
			}
			want := host.Request{Op: host.Models, Project: project, Provider: "pi", Refresh: tc.arg == "--refresh"}
			if !reflect.DeepEqual(want, q) || h.Confirm != nil || h.Text != nil {
				t.Fatal(tc, q)
			}
			v := modelMenu(1)
			return host.Response{Models: &v}, nil
		})}
		if _, err := c.chooseModel(t.Context(), &d, tc.arg, script(t, tc.input)); err != nil || d != before || calls != 1 || strings.Contains(out.String(), "/model [") {
			t.Fatal(tc, err, d, calls)
		}
	}
}

func TestPickerRejectsStaleAndFailedResponses(t *testing.T) {
	for _, msg := range []string{"busy�", usecase.ErrChanged.Error()} {
		d := dialogue{provider: "pi", model: "old"}
		before := d
		var log strings.Builder
		c := Client{Err: &log, API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			if msg == "busy�" {
				return host.Response{}, errors.New("busy\x1b")
			}
			v := models.Build("codex", models.Snapshot{}, nil)
			return host.Response{Models: &v}, nil
		})}
		if _, err := c.chooseModel(t.Context(), &d, "--refresh", nil); err != nil || d != before || log.String() != "hive: "+msg+"\n" {
			t.Fatal(d, err, log.String())
		}
	}
}

func TestAbortAfterModelAnswerLeavesTheChoiceAlone(t *testing.T) {
	var out strings.Builder
	c := Client{Out: &out, API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		v := modelMenu(1)
		return host.Response{Models: &v}, nil
	})}
	d := dialogue{provider: "pi", model: "before"}
	before := d
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answer := lineFunc(func(context.Context) (string, error) { cancel(); return "1", nil })
	if _, err := c.chooseModel(ctx, &d, "", answer); !errors.Is(err, context.Canceled) || d != before {
		t.Fatal(err, d)
	}
}
