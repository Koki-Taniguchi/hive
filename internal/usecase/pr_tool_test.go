package usecase_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type prCall struct {
	op, project, thread string
	in                  agent.ToolInput
}

type fakePR struct {
	calls []prCall
	err   error
}

func (f *fakePR) record(op, project, thread string, in agent.ToolInput) (any, error) {
	f.calls = append(f.calls, prCall{op, project, thread, in})
	if f.err != nil {
		return nil, f.err
	}
	return op + " result", nil
}
func (f *fakePR) ReadPR(_ context.Context, project, thread, url string) (any, error) {
	return f.record("read", project, thread, agent.ToolInput{PRURL: url})
}
func (f *fakePR) CreatePR(_ context.Context, project, thread string, in agent.ToolInput) (any, error) {
	return f.record("create", project, thread, in)
}
func (f *fakePR) UpdatePR(_ context.Context, project, thread string, in agent.ToolInput) (any, error) {
	return f.record("update", project, thread, in)
}
func (f *fakePR) CommentPR(_ context.Context, project, thread string, in agent.ToolInput) (any, error) {
	return f.record("comment", project, thread, in)
}
func (f *fakePR) MergePR(_ context.Context, project, thread string, in agent.ToolInput) (any, error) {
	return f.record("merge", project, thread, in)
}

// The running turn may own an isolated checkout. Its directory, not the
// project root, is the repository the code host sees.
func prService(t *testing.T, access policy.Tools, dir string) (*usecase.Service, agent.Grant, *fakePR) {
	t.Helper()
	ctx := t.Context()
	s := open(t, newStore(t), nil)
	s.Agents = nil
	pr := &fakePR{}
	s.PRTools = pr
	g := agent.Grant{Run: "current", Secret: "fixture"}
	turn := grantRecord(g, access)
	turn.At.Directory = dir
	err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		th := domain.Thread{ID: "root", Epoch: 1, Head: 1, Project: "/project", Title: "current work", Active: g.Run}
		if err := s.Threads.SaveThread(ctx, w, th); err != nil {
			return err
		}
		if err := s.Conversation.SaveTurn(ctx, w, turn); err != nil {
			return err
		}
		return s.Outbox.Reserve(ctx, w, domain.Effect{Thread: th.ID, Key: g.Run})
	})
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := s.Locks.TryThreadLock(ctx, "root")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	t.Cleanup(release)
	return s, g, pr
}

var prTools = []struct {
	tool, op string
	in       agent.ToolInput
}{
	{"pr_read", "read", agent.ToolInput{PRURL: "https://example.com/o/r/pull/1"}},
	{"pr_create", "create", agent.ToolInput{Title: "t", Body: "b", Base: "main", Head: "topic", Draft: true}},
	{"pr_update", "update", agent.ToolInput{PRURL: "u", Title: "t2", Base: "next"}},
	{"pr_comment", "comment", agent.ToolInput{PRURL: "u", Body: "looks good"}},
	{"pr_merge", "merge", agent.ToolInput{PRURL: "u", ExpectedHeadSHA: "abc", Method: "squash", DeleteBranch: true}},
}

func TestPRToolsUseAuthorizedCheckoutAndThread(t *testing.T) {
	for _, tc := range []struct{ dir, project string }{{"", "/project"}, {"/tree", "/tree"}} {
		t.Run(tc.project, func(t *testing.T) {
			s, g, pr := prService(t, policy.Tools{Enabled: true, PR: true, Write: true}, tc.dir)
			for _, call := range prTools {
				v, err := s.CallTool(t.Context(), g, call.tool, call.in)
				if err != nil || v != call.op+" result" {
					t.Fatal(call.tool, v, err)
				}
				want := prCall{call.op, tc.project, "root", call.in}
				if got := pr.calls[len(pr.calls)-1]; !reflect.DeepEqual(got, want) {
					t.Fatalf("got %+v want %+v", got, want)
				}
			}
			if len(pr.calls) != len(prTools) {
				t.Fatal(pr.calls)
			}
		})
	}
}

func TestPRToolsRequireGrantedAccess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		access  policy.Tools
		missing bool
		allowed []string
	}{
		{"no_pr", policy.Tools{Enabled: true, Write: true, Project: true}, false, nil},
		{"read_only", policy.Tools{Enabled: true, PR: true}, false, []string{"pr_read"}},
		{"unwired", policy.Tools{Enabled: true, PR: true, Write: true}, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, g, pr := prService(t, tc.access, "")
			if tc.missing {
				s.PRTools = nil
			}
			for _, call := range prTools {
				v, err := s.CallTool(t.Context(), g, call.tool, call.in)
				allowed := false
				for _, name := range tc.allowed {
					allowed = allowed || name == call.tool
				}
				if allowed != (err == nil) || !allowed && (v != nil || !errors.Is(err, usecase.ErrToolDenied)) {
					t.Fatal(call.tool, v, err)
				}
			}
			if len(pr.calls) != len(tc.allowed) {
				t.Fatal(pr.calls)
			}
		})
	}
}

func TestPRToolsRejectForeignGrantBeforeCodeHost(t *testing.T) {
	s, g, pr := prService(t, policy.Tools{Enabled: true, PR: true, Write: true}, "")
	g.Secret = "forged"
	for _, call := range prTools {
		if v, err := s.CallTool(t.Context(), g, call.tool, call.in); v != nil || !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal(call.tool, v, err)
		}
	}
	if len(pr.calls) != 0 {
		t.Fatal(pr.calls)
	}
}

func TestPRToolErrorsReachCaller(t *testing.T) {
	s, g, pr := prService(t, policy.Tools{Enabled: true, PR: true, Write: true}, "")
	pr.err = errors.New("head moved")
	for _, call := range prTools {
		if v, err := s.CallTool(t.Context(), g, call.tool, call.in); v != nil || !errors.Is(err, pr.err) {
			t.Fatal(call.tool, v, err)
		}
	}
}

func TestSendGrantsPROnlyWithEnabledToolsAndWiredPort(t *testing.T) {
	fixture := newStore(t)
	client := open(t, fixture, nil)
	pr := &fakePR{}
	client.PRTools = pr
	s := open(t, fixture, func(ctx context.Context, r agent.Request, _ agent.Hooks) (agent.Result, error) {
		if r.Key != "mcp" {
			return agent.Result{}, nil
		}
		// MCP alone grants no write access, so only the read reaches the port.
		if v, err := client.CallTool(ctx, r.Grant, "pr_read", agent.ToolInput{}); err != nil || v != "read result" {
			t.Fatal(v, err)
		}
		if _, err := client.CallTool(ctx, r.Grant, "pr_comment", agent.ToolInput{PRURL: "u", Body: "b"}); !errors.Is(err, usecase.ErrToolDenied) {
			t.Fatal(err)
		}
		return agent.Result{}, nil
	})
	s.PRTools = pr
	for _, tc := range []struct {
		key      string
		mcp, pr  bool
		withPort bool
	}{
		{"plain", false, false, true},
		{"mcp", true, true, true},
		{"unwired", true, false, false},
	} {
		subject := *s
		if !tc.withPort {
			subject.PRTools = nil
		}
		c := first(tc.key)
		c.MCP = tc.mcp
		at := send(t, &subject, c).Turn.At
		if at.Tools.Enabled != tc.mcp || at.Tools.PR != tc.pr {
			t.Fatal(tc.key, at.Tools)
		}
	}
	want := []prCall{{"read", "/project", "mcp", agent.ToolInput{}}}
	if !reflect.DeepEqual(pr.calls, want) {
		t.Fatal(pr.calls)
	}
}
