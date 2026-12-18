package provider

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestProviderSpecificProfileIsolation(t *testing.T) {
	base := []string{"HOME=/home", "PATH=/bin", "USER=u", "LOGNAME=l", "LANG=C", "LC_ALL=C", "LC_CTYPE=C", "TMPDIR=/tmp", "TZ=UTC", "XDG_CONFIG_HOME=/config", "XDG_DATA_HOME=/data", "XDG_CACHE_HOME=/cache"}
	profiles := map[string][]string{
		"codex":  {"CODEX_HOME=/c"},
		"claude": {"CLAUDE_CONFIG_DIR=/cl"},
		"agy":    {"ANTIGRAVITY_DATA_DIR=/a"},
		"pi":     {"PI_CODING_AGENT_DIR=/pi"},
	}
	env := append(slices.Clone(base),
		"HOME",
		"OPENAI_API_KEY=dummy",
		"ANTHROPIC_API_KEY=dummy",
		"PI_CODING_AGENT_DIR_MORE=value", "PI_CODING_AGENT_SESSION_DIR=/p=s",
		"SHELL=/bin/zsh", "CLAUDE_CODE_SKIP_PROMPT_HISTORY=0", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=0",
	)
	for _, vars := range profiles {
		env = append(env, vars...)
	}
	f := script("")
	reg := New(f, env)
	for name, vars := range profiles {
		c, err := reg.Resolve(name, "model")
		if err != nil {
			t.Fatal(err)
		}
		want := append(slices.Clone(base), vars...)
		ref, err := New(f, want).Resolve(name, "model")
		if err != nil || ref.Target != c.Target || c.Target.Model != "model" || len(c.Target.Profile) != 64 {
			t.Fatal(name, ref.Target, c.Target, err)
		}
		slices.Sort(want)
		if name == "claude" {
			want = append(want, "CLAUDE_CODE_SKIP_PROMPT_HISTORY=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
		}
		if _, err := c.Driver.Run(t.Context(), request(), agent.Hooks{}); !errors.Is(err, io.EOF) || !slices.Equal(want, f.launch.Env) {
			t.Fatal(name, f.launch.Env, err)
		}
		// A transport cannot mutate subsequent sessions' environments.
		f.launch.Env[0] = "LEAK=1"
		if _, err := c.Driver.Run(t.Context(), request(), agent.Hooks{}); !errors.Is(err, io.EOF) || !slices.Equal(want, f.launch.Env) {
			t.Fatal(name, f.launch.Env, err)
		}
	}
}

func TestProfileFieldBoundaries(t *testing.T) {
	// The concatenation of these entries would otherwise be identical.
	a, _ := New(nil, []string{"HOME=/h", "PATH=/p"}).Resolve("codex", "")
	b, _ := New(nil, []string{"HOME=/hPATH=/p"}).Resolve("codex", "")
	if a.Target.Profile == b.Target.Profile {
		t.Fatal("distinct environments have the same profile")
	}
}

func TestNativeArgumentBounds(t *testing.T) {
	for _, arg := range []string{"--bad", "a\nb", "a\rb", "a\x00b", strings.Repeat("a", 4096), strings.Repeat("a", 4097)} {
		for _, model := range []bool{true, false} {
			r := request()
			if model {
				r.Model = arg
			} else {
				r.ResumeID = arg
			}
			f := script("")
			_, err := f.run(t, "claude", r, agent.Hooks{})
			if len(arg) == 4096 {
				if !errors.Is(err, io.EOF) || f.calls != 1 || !slices.Contains(f.launch.Args, arg) {
					t.Fatal(model, f.calls, err)
				}
			} else if err == nil || f.calls != 0 {
				t.Fatal(model, len(arg), f.calls, err)
			}
		}
	}
}
