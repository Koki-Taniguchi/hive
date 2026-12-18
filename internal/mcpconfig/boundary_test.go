package mcpconfig

import (
	"fmt"
	"strings"
	"testing"
)

func TestEndpointSyntaxAndByteLimit(t *testing.T) {
	const prefix = "https://host.invalid/"
	full := prefix + strings.Repeat("x", 4096-len(prefix))
	for _, address := range []string{full, prefix + "path", "http://[::1]"} {
		if !ValidURL(address) {
			t.Error("rejected endpoint", len(address))
		}
	}
	for _, address := range []string{full + "x", prefix + "#", prefix + "a$b", prefix + "a\\b", prefix + "\x80", "ftp://127.0.0.1/mcp", "https://example.invalid:bad"} {
		if ValidURL(address) {
			t.Error("accepted endpoint", len(address))
		}
	}
}

func TestStdioLimitsAtAndPastTheBoundary(t *testing.T) {
	for _, n := range []int{128, 129} {
		server := Server{Command: "tool", Args: make([]string, n)}
		if (server.Validate() == nil) != (n == 128) {
			t.Error("args", n)
		}
	}
	for _, n := range []int{64, 65} {
		server := Server{Command: "tool", Env: map[string]string{}}
		for i := range n {
			server.Env[fmt.Sprint("X", i)] = "${NAME}"
		}
		if (server.Validate() == nil) != (n == 64) {
			t.Error("environment", n)
		}
	}
	for _, bad := range []Server{
		{Command: "tool name"}, {Command: "$TOOL"}, {Command: "\ttool"}, {Command: "\xff"},
		{Command: "tool", Args: []string{"\n"}}, {Command: "tool", BearerEnv: "API"},
		{Command: "tool", OAuth: &OAuth{}}, {Command: "tool", Env: map[string]string{"X": "${X:-bad\tvalue}"}},
	} {
		if bad.Validate() == nil {
			t.Error(bad)
		}
	}
}

func TestHTTPSpecRejectsStdioAndInvalidScopes(t *testing.T) {
	const remote = "https://docs.invalid"
	for _, bad := range []Server{
		{URL: remote, Args: []string{"serve"}}, {URL: remote, Env: map[string]string{"X": "${OK}"}},
		{URL: remote, OAuth: &OAuth{ClientID: "\n"}}, {URL: remote, OAuth: &OAuth{ClientID: "ok", SecretEnv: "!"}},
		{URL: remote, OAuth: &OAuth{SecretEnv: "PRIVATE"}},
	} {
		if bad.Validate() == nil {
			t.Error(bad)
		}
	}
	for _, scope := range []string{"", "\tread", "one two", `a"b`, `a\b`} {
		if (Server{URL: remote, OAuth: &OAuth{Scopes: []string{scope}}}).Validate() == nil {
			t.Errorf("scope %q", scope)
		}
	}
	for _, n := range []int{32, 33} {
		o := &OAuth{}
		for i := range n {
			o.Scopes = append(o.Scopes, fmt.Sprint("scope", i))
		}
		if ((Server{URL: remote, OAuth: o}).Validate() == nil) != (n == 32) {
			t.Error("scopes", n)
		}
	}
}

func TestDisabledMarkerMustBeEmpty(t *testing.T) {
	off, on := false, true
	if !(Server{Enabled: &on}).Active() || (Server{Enabled: &off}).Active() {
		t.Fatal("activation")
	}
	if err := (Server{Enabled: &off}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, v := range []Server{
		{Enabled: &on},
		{Enabled: &off, Args: []string{"a"}},
		{Enabled: &off, Env: map[string]string{"X": "${Y}"}},
		{Enabled: &off, OAuth: &OAuth{}},
		{Enabled: &off, BearerEnv: "X"},
		{Enabled: &off, URL: "bad"},
		{Enabled: &off, Command: "-bad"},
	} {
		if v.Validate() == nil {
			t.Fatal(v)
		}
	}
}
