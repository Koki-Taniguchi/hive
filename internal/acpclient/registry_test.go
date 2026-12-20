package acpclient

import (
	"errors"
	"strings"
	"testing"
)

func validAgent() AgentSpec {
	return AgentSpec{ID: "dsh", Name: "My agent (dev)", Command: "dsh", Args: []string{"--profile", "acp"}, Source: SourceCustom}
}

func TestBuiltinRegistry(t *testing.T) {
	got := BuiltinRegistry()
	seen := map[string]bool{}
	for _, a := range got {
		if err := a.Validate(); err != nil {
			t.Error(err)
		}
		if a.Source != SourceRegistry || !a.Builtin || a.Version != "" || a.SHA256 != "" || a.InstallDir != "" {
			t.Errorf("not a clean registry entry: %+v", a)
		}
		seen[a.ID] = true
	}
	if len(seen) != len(got) || !seen["kiro"] || !seen["opencode"] || !seen["gemini-acp"] {
		t.Fatalf("registry ids: %v", seen)
	}
	got[0].Args[0] = "changed"
	if BuiltinRegistry()[0].Args[0] == "changed" {
		t.Fatal("BuiltinRegistry shares its entries")
	}
}

func TestAgentSpecValidate(t *testing.T) {
	ok := []func(*AgentSpec){
		func(*AgentSpec) {},
		func(a *AgentSpec) { a.ID = "a-b_c9" },
		func(a *AgentSpec) { a.Source = SourceRegistry; a.Builtin = true },
		func(a *AgentSpec) { a.Command = "/opt/homebrew/bin/opencode"; a.Args = nil },
		func(a *AgentSpec) { a.Args = []string{"--env=$HOME", "a b", "x;y"} },
		func(a *AgentSpec) { a.SHA256 = strings.Repeat("ab", 32) },
		func(a *AgentSpec) { a.SHA256 = strings.Repeat("AB", 32) },
	}
	for i, mutate := range ok {
		a := validAgent()
		mutate(&a)
		if err := a.Validate(); err != nil {
			t.Errorf("case %d: %v", i, err)
		}
	}
	bad := map[string]func(*AgentSpec){
		"empty id":           func(a *AgentSpec) { a.ID = "" },
		"upper id":           func(a *AgentSpec) { a.ID = "Kiro" },
		"dotted id":          func(a *AgentSpec) { a.ID = "a.b" },
		"traversal id":       func(a *AgentSpec) { a.ID = "../x" },
		"empty name":         func(a *AgentSpec) { a.Name = " " },
		"control name":       func(a *AgentSpec) { a.Name = "a\nb" },
		"empty command":      func(a *AgentSpec) { a.Command = "" },
		"command line":       func(a *AgentSpec) { a.Command = "opencode acp" },
		"chained command":    func(a *AgentSpec) { a.Command = "a;b" },
		"substitution":       func(a *AgentSpec) { a.Command = "$(agent)" },
		"tilde":              func(a *AgentSpec) { a.Command = "~/bin/agent" },
		"quoted":             func(a *AgentSpec) { a.Command = `"agent"` },
		"control command":    func(a *AgentSpec) { a.Command = "agent\x00" },
		"empty argument":     func(a *AgentSpec) { a.Args = []string{"acp", ""} },
		"control argument":   func(a *AgentSpec) { a.Args = []string{"a\x1bb"} },
		"short sha256":       func(a *AgentSpec) { a.SHA256 = "abcd" },
		"odd sha256":         func(a *AgentSpec) { a.SHA256 = strings.Repeat("a", 63) },
		"non-hex sha256":     func(a *AgentSpec) { a.SHA256 = strings.Repeat("zz", 32) },
		"empty source":       func(a *AgentSpec) { a.Source = "" },
		"unsupported source": func(a *AgentSpec) { a.Source = "npm" },
	}
	for name, mutate := range bad {
		a := validAgent()
		mutate(&a)
		if err := a.Validate(); !errors.Is(err, ErrInvalidAgent) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInstallPath(t *testing.T) {
	ok := []struct{ home, id, version, want string }{
		{"/home/u/.hive", "opencode", "1.2.3", "/home/u/.hive/tools/opencode/1.2.3"},
		{"/home/u/.hive/", "gemini-acp", "v0.4.0-beta+1", "/home/u/.hive/tools/gemini-acp/v0.4.0-beta+1"},
		{"/home/u/x/../.hive", "kiro", "2", "/home/u/.hive/tools/kiro/2"},
		{"/", "a_b", "1..2", "/tools/a_b/1..2"},
	}
	for _, tc := range ok {
		got, err := InstallPath(tc.home, tc.id, tc.version)
		if err != nil || got != tc.want {
			t.Errorf("InstallPath(%q, %q, %q) = %q, %v", tc.home, tc.id, tc.version, got, err)
		}
	}
	bad := []struct{ home, id, version string }{
		{"", "opencode", "1"},
		{".hive", "opencode", "1"},
		{"/h", "", "1"},
		{"/h", "..", "1"},
		{"/h", "a/b", "1"},
		{"/h", "opencode", ""},
		{"/h", "opencode", "."},
		{"/h", "opencode", ".."},
		{"/h", "opencode", "../x"},
		{"/h", "opencode", "1/../../x"},
		{"/h", "opencode", ".hidden"},
		{"/h", "opencode", `1\2`},
		{"/h", "opencode", "1 2"},
		{"/h", "opencode", "-1"},
	}
	for _, tc := range bad {
		if got, err := InstallPath(tc.home, tc.id, tc.version); !errors.Is(err, ErrInvalidInstallPath) || got != "" {
			t.Errorf("InstallPath(%q, %q, %q) = %q, %v", tc.home, tc.id, tc.version, got, err)
		}
	}
}

func TestVerifyChecksum(t *testing.T) {
	const hello = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	for _, want := range []string{"", hello, strings.ToUpper(hello)} {
		if err := VerifyChecksum([]byte("hello"), want); err != nil {
			t.Errorf("%q: %v", want, err)
		}
	}
	for _, want := range []string{strings.Repeat("0", 64), hello[:63], hello + "0", " " + hello} {
		err := VerifyChecksum([]byte("hello"), want)
		if !errors.Is(err, ErrChecksumMismatch) || !strings.Contains(err.Error(), "got "+hello) {
			t.Errorf("%q: %v", want, err)
		}
	}
}

func TestNegotiateProtocol(t *testing.T) {
	cases := []struct {
		supported []ProtocolVersion
		want      ProtocolVersion
	}{
		{nil, ProtocolV1},
		{[]ProtocolVersion{ProtocolV1}, ProtocolV1},
		{[]ProtocolVersion{"v3"}, ProtocolV1},
		{[]ProtocolVersion{ProtocolV1, ProtocolV2Preview}, ProtocolV2Preview},
		{[]ProtocolVersion{ProtocolV2Preview}, ProtocolV2Preview},
	}
	for _, tc := range cases {
		if got := NegotiateProtocol(tc.supported); got != tc.want {
			t.Errorf("NegotiateProtocol(%v) = %s", tc.supported, got)
		}
	}
}
