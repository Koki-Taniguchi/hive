package terminal

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Return EOF on a retry. A loop that swallows the first error must fail
// the assertion immediately, even under mutation testing.
type failedInput struct{ reads int }

func (in *failedInput) Read([]byte) (int, error) {
	in.reads++
	if in.reads == 1 {
		return 0, errors.New("read\x1b[31m failed")
	}
	return 0, io.EOF
}

func TestInteractiveReadFailureStaysInTextMode(t *testing.T) {
	var log strings.Builder
	var input failedInput
	c := Client{
		Projects: fixtureProjects{}, Interactive: true,
		In: &input, Out: io.Discard, Err: &log,
	}
	if code := c.Run(t.Context(), nil); code != 1 || input.reads != 1 || log.String() != "hive: read�[31m failed\n" {
		t.Fatalf("exit = %d, reads = %d, stderr = %q", code, input.reads, log.String())
	}
}

func TestLaunchKeepsOptionValuesAndLiteralPromptsSeparate(t *testing.T) {
	for _, line := range []string{
		"exec --output-format text --verbose --cd /link -m chosen -- --resume",
		"--print --verbose --cd=/link --model=chosen --output-format=text -- --resume",
		"-C /link -p --verbose -m chosen -- --resume",
	} {
		got, err := parseLaunch(fixtureProjects{}, strings.Fields(line))
		if err != nil || !got.verbose || !got.print || got.json || got.dir != testProject || got.model != "chosen" || got.resume || got.prompt != "--resume" {
			t.Fatal(line, got, err)
		}
	}
	for _, line := range []string{"exec", "fork", "resume", "-c", "--continue", "--resume"} {
		got, err := parseLaunch(fixtureProjects{}, []string{line})
		if err != nil || got.prompt != "" || got.print != (line == "exec") || got.fork != (line == "fork") || got.resume == (line == "exec") || got.last != (line == "-c" || line == "--continue") {
			t.Fatal(line, got, err)
		}
	}
	for _, line := range []string{"--cd=/missing", "--cd /missing", "../missing", "/missing", "./missing", "--provider pi/", "-m", "--model=", "-m value --cd", "-p --output-format", "-p --output-format=", "--verbose=false", "-p --history-budget 999999999999999999999999"} {
		if _, err := parseLaunch(fixtureProjects{}, strings.Fields(line)); err == nil {
			t.Error(line)
		}
	}
}

func TestLaunchComparisonIsValidatedPerMember(t *testing.T) {
	for _, mode := range []string{"", "--permission-mode plan", "--permission-mode acceptEdits"} {
		c := Client{Projects: fixtureProjects{}, In: strings.NewReader(""), Out: io.Discard, Err: io.Discard,
			Settings: func() (domain.Settings, error) {
				t.Fatal("applied one default to a group")
				return domain.Settings{}, nil
			},
			Capabilities: func(string) agent.Capabilities {
				t.Fatal("applied one permission to a group")
				return agent.Capabilities{}
			},
		}
		got, machine, err := c.start(t.Context(), strings.Fields("-p --json --provider pi/sub --provider claude/sonnet "+mode+" message"))
		if err != nil || !machine || got.Op != host.Compare || !slices.Equal(got.Choices, []string{"pi/sub", "claude/sonnet"}) || got.Submit.Text != "message" || got.Submit.Provider != "" || got.Submit.Model != "" || got.Submit.Plan != (mode == "--permission-mode plan") {
			t.Fatal(mode, got, err)
		}
	}
}

func TestSelectedProviderGovernsLaunchPermissions(t *testing.T) {
	th := domain.Thread{ID: "id", Project: "/other", Target: policy.Target{Provider: "claude"}, Permission: policy.Auto}
	c := Client{Projects: fixtureProjects{}, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.List {
			t.Fatal(q)
		}
		return host.Response{Threads: []domain.Thread{th}}, nil
	})}
	for _, tc := range []struct {
		mode     string
		accepted bool
	}{
		{"acceptEdits", true}, {"workspace-write", false},
	} {
		got, _, err := c.start(t.Context(), strings.Fields("exec resume --all id --permission-mode "+tc.mode+" message"))
		if (err == nil) != tc.accepted || tc.accepted && (got.Submit.Thread != "id" || got.Submit.ExpectedPermission != policy.Auto || got.Submit.Permission != policy.Permission(tc.mode)) {
			t.Fatal(tc, got, err)
		}
	}
	th.Plan = true
	l := launch{selected: th, resume: true}
	if !l.request().Submit.Plan {
		t.Fatal("lost plan")
	}
	l.permission = policy.Default
	if l.request().Submit.Plan {
		t.Fatal("explicit permission did not end plan")
	}
}

func TestExplicitModelBeatsDefaultAndPrintKeepsInputErrors(t *testing.T) {
	c := Client{Projects: fixtureProjects{}, In: iotest.ErrReader(io.ErrClosedPipe), Settings: func() (domain.Settings, error) {
		return domain.Settings{Defaults: domain.Preferences{Provider: "claude", Providers: map[string]domain.ProviderPreferences{"claude": {Model: "from-settings"}}}}, nil
	}}
	q, _, err := c.start(t.Context(), strings.Fields("-p -m explicit --verbose text"))
	if err != nil || q.Submit.Provider != "claude" || q.Submit.Model != "explicit" || !c.Verbose {
		t.Fatal(q, c.Verbose, err)
	}
	if _, _, err := c.start(t.Context(), []string{"-p"}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	c.Interactive = true
	if _, _, err := c.start(t.Context(), []string{"-p"}); err == nil || !strings.Contains(err.Error(), "piped stdin") {
		t.Fatal(err)
	}
	c.Capabilities = func(name string) agent.Capabilities { return agent.Capabilities{Plan: false} }
	if _, _, err := c.start(t.Context(), strings.Fields("-p --permission-mode plan work")); !errors.Is(err, usecase.ErrPlanUnavailable) {
		t.Fatal(err)
	}
}
