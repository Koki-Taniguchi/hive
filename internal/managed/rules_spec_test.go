package managed

import (
	_ "embed"
	"errors"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

//go:embed testdata/ceiling.txt
var ceilingCases string

//go:embed testdata/run.txt
var runCases string

func TestCeilingMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(ceilingCases), "\n")
	if len(rows) != 30 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		f := strings.Fields(row)
		var p Policy
		if f[1] != "none" {
			p.MaxPermission = policy.Permission(f[1])
		}
		requested := policy.Permission(f[0])
		if got, err := p.EnforcePermission(requested); (err == nil) != (f[2] == "1") || err == nil && got != requested {
			t.Error(row, got, err)
		}
	}
}

func TestRunMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(runCases), "\n")
	if len(rows) != 32+180 {
		t.Fatal(len(rows))
	}
	for _, row := range rows {
		f := strings.Fields(row)
		p := Policy{Defaults: Defaults{Provider: "claude", Model: "opus"}}
		target, mode := policy.Target{Provider: "claude", Model: "opus"}, policy.Permission("")
		if f[0] == "target" {
			on := func(i int) bool { return f[1][i] == '1' }
			if !on(2) {
				// Another CLI has no locked model but its own default.
				p.Defaults.Provider = "codex"
				p.Defaults.Model, target.Model = "", ""
			}
			if !on(4) {
				target.Model = "haiku"
			}
			if on(1) {
				p.Locked = append(p.Locked, "provider")
			}
			if on(3) {
				p.Locked = append(p.Locked, "model")
			}
			if !on(0) {
				p.DeniedProviders = []string{"claude"}
			}
		} else {
			mode = policy.Permission(f[1])
			if f[2] != "none" {
				p.MaxPermission = policy.Permission(f[2])
			}
			if f[3] != "none" {
				p.Locked, p.Defaults.Permission = []string{"permission_mode"}, policy.Permission(f[3])
			}
		}
		if err := p.CheckRun(target, mode); (err == nil) != (f[len(f)-1] == "1") || err != nil && !errors.Is(err, ErrPolicyViolation) {
			t.Error(row, err)
		}
	}
}
