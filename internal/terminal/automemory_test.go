package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestREPLMemoryImportSlashCommand(t *testing.T) {
	var calls []string
	var out, errBuf bytes.Buffer
	client := Client{
		Out: &out,
		Err: &errBuf,
		Manage: func(_ context.Context, kind string, args []string, _ string, _ host.Executor, w io.Writer) error {
			calls = append(calls, kind+":"+strings.Join(args, " "))
			if slices.Contains(args, "--fail") {
				return errors.New("import failed")
			}
			_, _ = io.WriteString(w, "imported\n")
			return nil
		},
	}
	in := answers(t,
		"/memory import --dry-run",
		"/memory import --project /other --no-llm",
		"/memory import --fail",
		"/quit",
	)
	if err := client.repl(context.Background(), launch{dir: testProject}, in); err != nil {
		t.Fatalf("repl failed: %v", err)
	}
	want := []string{
		"memory-import:--project " + testProject + " --dry-run",
		"memory-import:--project /other --no-llm",
		"memory-import:--project " + testProject + " --fail",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("Manage calls = %#v, want %#v", calls, want)
	}
	if !strings.Contains(out.String(), "imported") || !strings.Contains(errBuf.String(), "import failed") {
		t.Fatalf("unexpected out=%q err=%q", out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	client.Manage = nil
	if err := client.repl(context.Background(), launch{dir: testProject}, answers(t, "/memory import", "/quit")); err != nil {
		t.Fatalf("repl nil manage: %v", err)
	}
	if !strings.Contains(errBuf.String(), "/memory import is unavailable") {
		t.Fatalf("expected unavailable message, got %q", errBuf.String())
	}
}

func TestREPLSkillsSlashCommands(t *testing.T) {
	var manageCalls []string
	var prompts []string
	var out, errBuf bytes.Buffer
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op == host.Send {
			prompts = append(prompts, q.Submit.Text)
			return answerFor(q, domain.Turn{Status: domain.Completed}), nil
		}
		return host.Response{}, nil
	})
	client := Client{
		API: api,
		Out: &out,
		Err: &errBuf,
		Manage: func(_ context.Context, kind string, args []string, _ string, _ host.Executor, w io.Writer) error {
			manageCalls = append(manageCalls, kind+":"+strings.Join(args, " "))
			if slices.Contains(args, "fail") {
				return errors.New("skills boom")
			}
			_, _ = io.WriteString(w, "skills-ok\n")
			return nil
		},
	}
	in := answers(t,
		"/skills",
		"/skills agents --project /custom",
		"/skills fail",
		"/skill",
		"/skill rex",
		"/skill rex open a tab",
		"/quit",
	)
	if err := client.repl(context.Background(), launch{dir: testProject, provider: "codex"}, in); err != nil {
		t.Fatalf("repl failed: %v", err)
	}
	wantManage := []string{
		"skills:list --project " + testProject,
		"skills:agents --project /custom",
		"skills:fail --project " + testProject,
	}
	if !slices.Equal(manageCalls, wantManage) {
		t.Fatalf("manageCalls = %#v, want %#v", manageCalls, wantManage)
	}
	wantPrompts := []string{"Use $rex", "$rex open a tab"}
	if !slices.Equal(prompts, wantPrompts) {
		t.Fatalf("prompts = %#v, want %#v", prompts, wantPrompts)
	}
	if !strings.Contains(errBuf.String(), "skills boom") || !strings.Contains(errBuf.String(), "/skill <name>") {
		t.Fatalf("unexpected errBuf: %q", errBuf.String())
	}

	// Nil Manage handler fails gracefully.
	errBuf.Reset()
	client.Manage = nil
	if err := client.repl(context.Background(), launch{dir: testProject}, answers(t, "/skills", "/quit")); err != nil {
		t.Fatalf("repl nil manage: %v", err)
	}
	if !strings.Contains(errBuf.String(), "/skills is unavailable") {
		t.Fatalf("expected unavailable message, got %q", errBuf.String())
	}
}

func TestEnsureDefaultAutoMemoryRespectsOptOut(t *testing.T) {
	ctx := t.Context()
	mem := domain.Memory{Project: "/w"}
	var autoCalls int
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Notes:
			cp := mem
			return host.Response{Memory: &cp}, nil
		case host.AutoMemory:
			autoCalls++
			if q.Enable {
				mem.Revision++
				mem.AutoSince = mem.Revision
				mem.AutoDisabled = false
			} else {
				mem.Revision++
				mem.AutoSince = 0
				mem.AutoDisabled = true
			}
			return host.Response{}, nil
		}
		return host.Response{}, nil
	})
	c := Client{API: api, DefaultAutoMemory: true}
	c.ensureDefaultAutoMemory(ctx, "/w")
	if autoCalls != 1 || mem.AutoSince == 0 {
		t.Fatalf("expected default auto-memory activation, calls=%d mem=%+v", autoCalls, mem)
	}
	// Already enabled -> no extra call.
	c.ensureDefaultAutoMemory(ctx, "/w")
	if autoCalls != 1 {
		t.Fatalf("expected no duplicate call, got %d", autoCalls)
	}
	// Explicit opt-out -> stays disabled on future sessions.
	mem.AutoSince = 0
	mem.AutoDisabled = true
	c.ensureDefaultAutoMemory(ctx, "/w")
	if autoCalls != 1 || mem.AutoSince != 0 {
		t.Fatalf("opt-out should not be re-enabled, calls=%d mem=%+v", autoCalls, mem)
	}
}

func TestToolOptIns(t *testing.T) {
	for _, tt := range []struct {
		arg                           string
		enabled, write, threads, skip bool
	}{
		{"--memory-write", true, true, false, false}, {"--mcp", true, false, false, false},
		{"--read-threads", true, false, true, false}, {"--no-memory", false, false, false, true},
	} {
		q, _, err := parse(nil, strings.Fields("thread send "+tt.arg+" id ask"))
		a := q.Submit
		if err != nil || a.MCP != tt.enabled || a.WriteMemory != tt.write || a.IncludeMemory != tt.write || a.ReadThreads != tt.threads || a.SkipMemory != tt.skip {
			t.Fatal(q, err)
		}
	}
	for _, v := range []string{"on", "off"} {
		q, err := noteCommand("/w", "auto "+v)
		if err != nil || q.Op != host.AutoMemory || q.Enable != (v == "on") {
			t.Fatal(q, err)
		}
	}
}
