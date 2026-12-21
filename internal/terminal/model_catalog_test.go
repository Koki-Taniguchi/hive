package terminal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestPopupPickerAndTeamShareProfileCatalogs(t *testing.T) {
	var log strings.Builder
	d := dialogue{dir: "/repo", provider: "codex", model: "gpt-6.3-astra"}
	ctx := t.Context()
	calls := map[string]int{}
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Models || q.Refresh || q.Project != d.dir {
			t.Fatal(q)
		}
		calls[q.Provider]++
		var s models.Snapshot
		labels := map[string]string{}
		switch q.Provider {
		case "codex":
			s.Options = []models.Option{{ID: "gpt-6.3-astra", Label: "Astra", Efforts: []string{"low", "ultra"}}}
		case "agy":
			s.Options = []models.Option{
				{ID: "gemini-4-carbon-high", Label: "Gemini Carbon (High)"},
				{ID: "gemini-4-carbon-low", Label: "Gemini Carbon (Low)"},
				{ID: "gemini-future-low", Label: "Future (Low)"},
				{ID: "gemini-orchestrator", Label: "Coordinator"},
			}
			labels["gemini-future"] = "新しいモデル"
		case "claude":
			s.Options = []models.Option{{ID: "fable", Label: "Fable", Efforts: []string{"low", "max"}}}
		case "pi":
			return host.Response{}, errors.New("unavailable")
		}
		s.At = time.Now()
		v := models.Build(q.Provider, s, labels)
		return host.Response{Models: &v}, nil
	})
	c := Client{API: api, Out: &log, Err: &log, Raw: func() (func(), error) { return func() {}, nil }}
	c.catalog = catalogsForLine(ctx, api, d)
	for _, test := range []struct {
		query, want string
		submit      bool
	}{
		{"/model carbon", "agy/gemini-4-carbon", true},
		{"/model 新しい", "agy/gemini-future", true},
		{"/model fable", "claude/fable", true},
		{"/team set coding agy/gemini-fut", "agy/gemini-future", false},
		{"/model deepseek", "pi/deepseek/deepseek-chat", true},
		{"/model --refresh ag", "agy", true},
	} {
		p := c.popup(d, test.query, nil)
		if len(p.Items) != 1 || p.Items[0].Label != test.want || p.Items[0].Submit != test.submit {
			t.Fatal(test, p)
		}
	}
	for prefix, want := range map[string][]string{
		"/model fab":                                 {"claude/fable"},
		"/model Carbon":                              {"agy/gemini-4-carbon"},
		"/team set coding 新しい":                       {"agy/gemini-future"},
		"/model agy/gemini-4-":                       {"agy/gemini-4-carbon"},
		"/team set coding agy/gemini-4-carbon ":      {"high", "low"},
		"/team set coding agy/gemini-4-carbon-high ": {"high", "low"},
		"/team set coding agy/gemini-orchestrator ":  nil,
		"/effort ":           {"default", "low", "ultra"},
		"/model claude/":     {"claude/fable"},
		"/model --refresh a": {"agy"},
		"@fab":               {"@fable "},
	} {
		if got := c.complete(d, prefix).Candidates; !slices.Equal(got, want) {
			t.Fatal(prefix, got, want)
		}
	}
	if agent.Targets("@fable please") != "claude/fable" {
		t.Fatal("missing Fable alias")
	}
	for _, tc := range []struct{ filter, p, m string }{
		{"Gemini 4 Carbon", "agy", "gemini-4-carbon"},
		{"fable", "claude", "fable"},
		{"新しい", "agy", "gemini-future"},
	} {
		next := d
		in := lineinput.New(strings.NewReader(tc.filter+"\r"), &log)
		if ok, err := c.chooseModel(ctx, &next, "", in); err != nil || !ok || next.provider != tc.p || next.model != tc.m {
			t.Fatal(tc, err, next)
		}
	}
	if strings.Contains(log.String(), "gemini-4-carbon-high") || strings.Contains(log.String(), "gemini-4-neon") {
		t.Fatal("leaked variant or stale example", log.String())
	}
	for _, p := range modelProviders {
		if calls[p] != 1 {
			t.Fatal(calls)
		}
	}
	if v := c.modelCatalog("agy"); v.Source != "cache" {
		t.Fatal(v)
	} else {
		log.Reset()
		renderModels(&log, v)
		if !strings.Contains(log.String(), "Gemini Carbon  ·  low / high") {
			t.Fatal(log.String())
		}
	}
}

func TestRefreshAnotherProviderAndCancel(t *testing.T) {
	ctx := t.Context()
	var log strings.Builder
	d := dialogue{dir: "/repo", provider: "claude", model: "fable", effort: policy.EffortMax, effortOverride: policy.EffortMax}
	calls := 0
	c := Client{Out: &log, Err: &log, Raw: func() (func(), error) { return func() {}, nil }, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		calls++
		if !q.Refresh || q.Op != host.Models || q.Provider != "agy" || q.Project != "/repo" {
			t.Fatal(q)
		}
		v := models.Build("agy", models.Snapshot{At: time.Now(), Options: []models.Option{{ID: "future-model-low", Label: "Future (Low)"}}}, nil)
		v.Refresh = "updated"
		return host.Response{Models: &v}, nil
	})}
	c.catalog = catalogsForLine(ctx, c.API, d)
	before := d
	for _, tc := range []struct{ arg, keys string }{
		{"--refresh missing", ""}, {"--refresh agy extra", ""}, {"--refresh agy", "\x1b"},
	} {
		if ok, err := c.chooseModel(ctx, &d, tc.arg, lineinput.New(strings.NewReader(tc.keys), &log)); ok || err != nil || d != before {
			t.Fatal(tc, ok, d, err)
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	if ok, err := c.chooseModel(ctx, &d, "--refresh agy", lineinput.New(strings.NewReader("future\r"), &log)); !ok || err != nil || d.model != "future-model" || d.provider != "agy" || d.effort != "" || d.effortOverride != "" || calls != 2 || !strings.Contains(log.String(), "Using provider default") {
		t.Fatal(d, err, calls, log.String())
	}
	if opts := c.popup(d, "/effort ", nil).Items; len(opts) != 2 || opts[1].Label != "low" {
		t.Fatal(opts)
	}
	d = before
	log.Reset()
	if ok, err := c.chooseModel(ctx, &d, "--refresh agy", lineinput.New(strings.NewReader("\r"), &log)); !ok || err != nil || d.provider != "agy" || d.model != models.Default || strings.Contains(log.String(), "Switch CLI  Codex") {
		t.Fatal(d, err, log.String())
	}
}

func TestEffortFollowsFamilyAndLegacyModelNames(t *testing.T) {
	var out strings.Builder
	ctx := t.Context()
	c := Client{Out: &out, Err: &out}
	d := dialogue{provider: "codex"}
	if ok, err := c.chooseModel(ctx, &d, "agy/gemini-4-carbon-high", nil); !ok || err != nil || d.model != "gemini-4-carbon" || d.effort != "high" {
		t.Fatal(d, err)
	}
	c.handleEffort(&d, "low", ctx, nil)
	c.handleEffort(&d, "xhigh", ctx, nil)
	if d.model != "gemini-4-carbon" || d.effort != "low" || !strings.Contains(out.String(), "/model --refresh agy") {
		t.Fatal(d, out.String())
	}
	c.handleEffort(&d, "default", ctx, nil)
	if d.effort != "" || d.effortOverride != "" || strings.Contains(d.choice(), "-high") {
		t.Fatal(d)
	}
	l := launch{provider: "agy", model: "gemini-4-carbon-high", effort: "medium"}
	q := l.request().Submit
	if q.Model != "gemini-4-carbon" || q.Effort != "medium" || newDialogue(l).effort != "medium" {
		t.Fatal(q)
	}
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	c.handleTeam(ctx, &orch, &d, "set coding agy/gemini-4-carbon xhigh")
	if r, _ := domain.RoleByID(orch.roles, "coding"); r.Primary.Model != "gemini-4-neon" {
		t.Fatal(r)
	}
	c.handleTeam(ctx, &orch, &d, "set coding agy/gemini-4-carbon-high medium")
	d.access.plan = true
	before := d
	c.handleTeam(ctx, &orch, &d, "use coding")
	if d != before || !orch.enabled {
		t.Fatal(d)
	}
	d.access.plan = false
	c.handleTeam(ctx, &orch, &d, "use coding")
	if d.model != "gemini-4-carbon" || d.effort != "medium" || orch.enabled {
		t.Fatal(d)
	}
}

func TestOrchestrationHonorsExplicitEffort(t *testing.T) {
	ctx := t.Context()
	var out strings.Builder
	c := Client{Out: &out, Err: &out}
	d := newDialogue(launch{provider: "codex", dir: "/repo", effort: "medium"})
	orch := newOrchestratorState(domain.DefaultTeam(), true)
	orch.mode = domain.OrchDirect
	role, _, guide := c.routeOrchestrated(ctx, &d, &orch, "今日の天気を調べて")
	if role.ID != "search" || d.effort != "medium" || d.model != "gemini-4-hydrogen" || !strings.Contains(guide, "as the search specialist") || !strings.Contains(guide, `target="agy/gemini-4-hydrogen" [current] effort="medium"`) {
		t.Fatal(role, d, guide)
	}
	c.handleEffort(&d, "high", ctx, nil)
	c.routeOrchestrated(ctx, &d, &orch, "今日の天気を調べて")
	if d.effort != "high" {
		t.Fatal(d)
	}
	c.handleEffort(&d, "default", ctx, nil)
	c.routeOrchestrated(ctx, &d, &orch, "今日の天気を調べて")
	if d.effort != "low" {
		t.Fatal(d)
	}
	m := domain.MemberSpec{Provider: "agy", Model: "gemini-4-carbon", Effort: "medium"}
	if c.routedMember(m, "xhigh") != m || !strings.Contains(out.String(), "Using role effort medium") || c.supportsEffort("claude", "fable", policy.EffortUltra) {
		t.Fatal(out.String())
	}
}
