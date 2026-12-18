package terminal

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestAutoAndDangerousFlagsAndModes(t *testing.T) {
	// --auto and --dangerous / --dangerously-skip-permissions launch flags.
	l, err := parseLaunch(fixtureProjects{}, []string{"--auto", "-p", "hi"})
	if err != nil || l.permission != policy.Auto || l.dangerous {
		t.Fatalf("--auto got (%+v, %v)", l, err)
	}
	l2, err := parseLaunch(fixtureProjects{}, []string{"--dangerous", "-p", "hi"})
	if err != nil || l2.permission != policy.Bypass || !l2.dangerous {
		t.Fatalf("--dangerous got (%+v, %v)", l2, err)
	}
	l3, err := parseLaunch(fixtureProjects{}, []string{"--dangerously-skip-permissions", "-p", "hi"})
	if err != nil || l3.permission != policy.Bypass || !l3.dangerous {
		t.Fatalf("--dangerously-skip-permissions got (%+v, %v)", l3, err)
	}
	// Duplicate / conflicting permission flags must fail.
	for _, bad := range [][]string{
		{"--auto", "--dangerous", "-p", "hi"},
		{"--dangerous", "--permission-mode", "default", "-p", "hi"},
		{"--permission-mode", "plan", "--auto", "-p", "hi"},
	} {
		if _, err := parseLaunch(fixtureProjects{}, bad); err == nil {
			t.Errorf("expected error for %v", bad)
		}
	}

	// Session-wide dangerous persists across submissions in permissionChoice.apply.
	p := permissionChoice{dangerous: true, next: policy.Bypass}
	if p.current() != policy.Bypass || p.display() != "DANGEROUS" {
		t.Fatalf("unexpected dangerous state: %+v", p)
	}
	for range 2 {
		var sub usecase.Submit
		p.apply(&sub)
		if sub.Permission != policy.Bypass || !p.dangerous {
			t.Fatalf("dangerous should persist across turns: sub=%+v p=%+v", sub, p)
		}
	}

	// /auto and /dangerous slash handlers.
	var out, errOut bytes.Buffer
	c := Client{ANSI: true, Out: &out, Err: &errOut}
	p = permissionChoice{}
	c.enableAuto("codex", &p, "")
	if p.current() != policy.Auto || !strings.Contains(out.String(), "Auto mode enabled") {
		t.Fatalf("enableAuto codex: p=%+v out=%q", p, out.String())
	}
	c.enableAuto("codex", &p, "bad")
	if !strings.Contains(errOut.String(), "/auto [on|off]") {
		t.Fatalf("bad /auto arg: %q", errOut.String())
	}
	errOut.Reset()
	c.enableAuto("pi", &p, "on")
	if !strings.Contains(errOut.String(), "not supported") {
		t.Fatalf("unsupported /auto on pi: %q", errOut.String())
	}
	c.enableAuto("codex", &p, "off")
	if p.current() != policy.Default {
		t.Fatalf("/auto off: %+v", p)
	}

	// Dangerous toggle on, toggle off, explicit on/off, invalid arg, unsupported provider.
	errOut.Reset()
	out.Reset()
	c.toggleDangerous("claude", &p, "on")
	if !p.dangerous || !strings.Contains(errOut.String(), "DANGEROUS") {
		t.Fatalf("dangerous on: p=%+v err=%q", p, errOut.String())
	}
	c.permissions("claude", &p, "")
	if !strings.Contains(out.String(), "DANGEROUS") {
		t.Fatalf("permissions summary missing DANGEROUS: %q", out.String())
	}
	c.toggleDangerous("claude", &p, "") // toggles off
	if p.dangerous || p.current() != policy.Default {
		t.Fatalf("dangerous toggle off: %+v", p)
	}
	c.toggleDangerous("claude", &p, "on")
	c.permissions("claude", &p, "default") // /permissions default clears dangerous
	if p.dangerous || !strings.Contains(out.String(), "DANGEROUS mode disabled") {
		t.Fatalf("permissions default should clear dangerous: p=%+v out=%q", p, out.String())
	}
	c.toggleDangerous("claude", &p, "off")
	c.toggleDangerous("claude", &p, "invalid")
	c.toggleDangerous("unknown", &p, "on")
	if !strings.Contains(errOut.String(), "/dangerous [on|off]") || !strings.Contains(errOut.String(), "not supported") {
		t.Fatalf("unexpected errOut: %q", errOut.String())
	}

	// Prompt and footer reflect auto and dangerous modes.
	dAuto := dialogue{provider: "codex", access: permissionChoice{next: policy.Auto}, busy: "reject"}
	if got := c.composerPrompt(dAuto, statusSummary{}); !strings.Contains(got, "auto › ") {
		t.Fatalf("auto prompt = %q", got)
	}
	if got := c.composerFooter(dAuto, statusSummary{}, orchestratorState{}, 0, 120); !strings.Contains(got, "auto mode on") {
		t.Fatalf("auto footer = %q", got)
	}
	dDanger := dialogue{provider: "claude", access: permissionChoice{dangerous: true, next: policy.Bypass}, busy: "reject"}
	if got := c.composerPrompt(dDanger, statusSummary{}); !strings.Contains(got, "DANGEROUS › ") {
		t.Fatalf("dangerous prompt = %q", got)
	}
	if got := c.composerFooter(dDanger, statusSummary{}, orchestratorState{}, 0, 120); !strings.Contains(got, "⚠ DANGEROUS mode on") {
		t.Fatalf("dangerous footer = %q", got)
	}
}

func TestPermissionPickerOverlayAndREPLShortcuts(t *testing.T) {
	var out, errOut bytes.Buffer
	var modes []policy.Permission
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			modes = append(modes, q.Submit.Permission)
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: "t1", Target: policy.Target{Provider: "codex"}, Permission: q.Submit.Permission},
					Reply:  agent.Result{Text: "ok"},
				},
			}}, nil
		}
		return host.Response{}, nil
	})
	// 1) /auto -> sends with Auto
	// 2) /dangerous -> sends 2 turns, both with Bypass (session-wide!)
	// 3) /permissions -> opens overlay, Up selects last item ("dangerous"), then /permissions + Down x2 + Enter selects "auto", then /permissions + Esc cancels
	// 4) /exit
	script := "/auto\r" + "m1\r" + "/dangerous\r" + "m2\r" + "m3\r" +
		"/permissions\r\x1b[A\r" +
		"/permissions\r\x1b[B\x1b[B\r" +
		"/permissions\r\x1bx" +
		"/exit\r"
	c := Client{
		Projects:    fixtureProjects{},
		API:         api,
		ANSI:        true,
		Interactive: true,
		In:          strings.NewReader(script),
		Out:         &out,
		Err:         &errOut,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 100 },
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "codex"}, in); err != nil {
		t.Fatal(err)
	}
	want := []policy.Permission{policy.Auto, policy.Bypass, policy.Bypass}
	if len(modes) != len(want) || modes[0] != want[0] || modes[1] != want[1] || modes[2] != want[2] {
		t.Fatalf("modes = %v, want %v", modes, want)
	}

	// Cover all provider descriptions including claude acceptEdits.
	desc := permissionDescriptions("claude")
	if len(desc) != 5 || desc[1].label != "acceptEdits" || desc[4].label != "dangerous" {
		t.Fatalf("claude permissionDescriptions = %+v", desc)
	}
}
