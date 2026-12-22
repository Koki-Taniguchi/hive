package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/managed"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestManagePolicyCLI(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer

	if err := managePolicy(home, []string{"templates", "strict"}, &out); err != nil {
		t.Fatalf("templates strict: %v", err)
	}
	policyPath := filepath.Join(home, "managed-policy.json")
	if err := os.WriteFile(policyPath, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := managePolicy(home, []string{"check", policyPath}, &out); err != nil || !strings.Contains(out.String(), "Policy OK") {
		t.Fatalf("check file: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := managePolicy(home, []string{"show"}, &out); err != nil || !strings.Contains(out.String(), "acceptEdits") {
		t.Fatalf("show: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := managePolicy(home, []string{"settings"}, &out); err != nil || !strings.Contains(out.String(), "(locked)") {
		t.Fatalf("settings: %q err=%v", out.String(), err)
	}
}

type stubPolicyHost func(context.Context, host.Request, host.Events) (host.Response, error)

func TestPlannerChecksManagedPolicyAtCallTime(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "managed-policy.json")
	t.Setenv("HIVE_MANAGED_POLICY", file)
	s := localService(nil, dir, "hive")
	if s.CheckProvider("codex") == nil {
		t.Fatal("missing configured policy allowed a planner")
	}
	if err := os.WriteFile(file, []byte(`{"version":1,"allowed_providers":["claude"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if s.CheckProvider("codex") == nil || s.CheckProvider("claude") != nil {
		t.Fatal("planner ignored the provider allowlist")
	}
	if err := os.WriteFile(file, []byte(`{"version":1,"unknown":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if s.CheckProvider("claude") == nil {
		t.Fatal("invalid policy allowed a planner")
	}
}

func (f stubPolicyHost) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	return f(ctx, q, h)
}

func TestManagedPolicyDisablesDefaultDangerousPermission(t *testing.T) {
	for _, tc := range []struct {
		name string
		pol  managed.Policy
		want bool
	}{
		{"no policy", managed.Policy{}, true},
		{"max auto", managed.Policy{Version: 1, MaxPermission: policy.Auto}, false},
		{"max acceptEdits", managed.Policy{Version: 1, MaxPermission: policy.AcceptEdits}, false},
		{"max bypass no default", managed.Policy{Version: 1, MaxPermission: policy.Bypass}, true},
		{"max bypass with explicit default", managed.Policy{Version: 1, MaxPermission: policy.Bypass, Defaults: managed.Defaults{Permission: policy.Default}}, false},
		{"defaults auto", managed.Policy{Version: 1, Defaults: managed.Defaults{Permission: policy.Auto}}, false},
	} {
		if got := allowDefaultDangerous(tc.pol); got != tc.want {
			t.Errorf("%s: allowDefaultDangerous = %v, want %v", tc.name, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name       string
		policyJSON string
		args       []string
		wantPerm   policy.Permission
	}{
		{
			name:       "max_permission auto disables default dangerous",
			policyJSON: `{"version":1,"max_permission":"auto"}`,
			args:       []string{"--no-orch", "hello"},
			wantPerm:   "",
		},
		{
			name:       "defaults.permission_mode disables default dangerous",
			policyJSON: `{"version":1,"max_permission":"bypassPermissions","defaults":{"permission_mode":"default"}}`,
			args:       []string{"--no-orch", "hello"},
			wantPerm:   "",
		},
		{
			name:     "no managed policy enables default dangerous",
			args:     []string{"--no-orch", "hello"},
			wantPerm: policy.Bypass,
		},
		{
			name:     "print mode stays default without managed policy",
			args:     []string{"-p", "hello"},
			wantPerm: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homeDir := filepath.Join(t.TempDir(), "store")
			if err := os.Mkdir(homeDir, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HIVE_HOME", homeDir)
			t.Setenv("HIVE_MANAGED_POLICY", "")
			t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")
			if tc.policyJSON != "" {
				if err := os.WriteFile(filepath.Join(homeDir, "managed-policy.json"), []byte(tc.policyJSON), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var got []usecase.Submit
			api := stubPolicyHost(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				if q.Op == host.Send {
					got = append(got, q.Submit)
					return host.Response{Outcome: &usecase.Outcome{Turn: domain.Turn{
						Key:    q.Submit.Key,
						Status: domain.Completed,
						At:     policy.Anchor{Thread: q.Submit.ThreadID(), Target: policy.Target{Provider: "codex"}},
					}}}, nil
				}
				return host.Response{}, nil
			})
			in, err := os.CreateTemp(t.TempDir(), "stdin")
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if _, err := in.WriteString("/exit\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := in.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			code := endpoints{
				connect:     func(string) (host.Executor, error) { return api, nil },
				interactive: true,
			}.run(t.Context(), tc.args, in, &out, &stderr)
			if code != 0 {
				t.Fatalf("run(%v) failed (%d): %s", tc.args, code, stderr.String())
			}
			if len(got) != 1 || got[0].Permission != tc.wantPerm {
				t.Fatalf("submits = %+v, want single submit with permission %q", got, tc.wantPerm)
			}
		})
	}
}
