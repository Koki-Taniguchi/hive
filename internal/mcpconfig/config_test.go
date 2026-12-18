package mcpconfig

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestServerValidation(t *testing.T) {
	const addr = "https://example.invalid/mcp"
	for _, bad := range []string{"", "hive", "A", "a.b", "123", "../server", "a\n", strings.Repeat("a", 49)} {
		if ValidName(bad) {
			t.Fatal(bad)
		}
	}
	for _, name := range []string{"a", "a_1-2", strings.Repeat("a", 48)} {
		if !ValidName(name) {
			t.Fatal(name)
		}
	}
	for _, bad := range []string{"", "file:///etc", "https:foo", "http://example.invalid", "https://user:p@host", "https://x?token=y", "https://x#frag", "https://x?", "%", "https://${host}", "http://127.0.0.1.evil"} {
		if ValidURL(bad) {
			t.Fatal(bad)
		}
	}
	for _, ok := range []string{addr, "http://localhost:9000/", "http://[::1]:92", "http://127.0.0.1:80/x"} {
		if v := (Server{URL: ok}); v.Validate() != nil || v.Transport() != "http" {
			t.Fatal(v)
		}
	}
	for i, s := range []Server{
		{}, {Command: "../local"}, {Command: "-x"}, {Command: "x\n"}, {Command: "x", Args: []string{"--api-key=secret"}}, {Command: "x", Args: []string{"${KEY}"}}, {Command: "x", Env: map[string]string{"BAD KEY": "${X}"}}, {Command: "x", Env: map[string]string{"KEY": "value"}},
		{Command: "x", URL: addr}, {URL: addr, Env: map[string]string{"X": "a"}}, {URL: addr, BearerEnv: "-t"}, {URL: addr, BearerEnv: "KEY", OAuth: &OAuth{}},
		{URL: addr, OAuth: &OAuth{SecretEnv: "X"}}, {URL: addr, OAuth: &OAuth{ClientID: "name", SecretEnv: "-bad"}}, {URL: addr, OAuth: &OAuth{Scopes: []string{"a b"}}},
	} {
		if s.Validate() == nil {
			t.Fatal(i)
		}
	}
	if v := (Server{Command: "/a path/tool", Args: []string{"server", "--stdio"}}); v.Validate() != nil || v.Transport() != "stdio" {
		t.Fatal(v)
	}
}

func TestInheritanceAndMasks(t *testing.T) {
	var c Catalog
	parent := Server{Command: "a"}
	local := Server{URL: "https://local.invalid"}
	edit := func(scope, op string, v Server, ok bool) {
		t.Helper()
		if err := c.Set(scope, "demo", op, v); (err == nil) != ok {
			t.Fatal(scope, op, v, err)
		}
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	edit("", "remove", parent, false)
	edit("/a", "disable", parent, false)
	edit("", "add", parent, true)
	edit("", "add", parent, false)
	edit("/a", "disable", parent, true)
	if c.Effective("/a")["demo"].Active() || !c.Effective("/b")["demo"].Active() {
		t.Fatal(c)
	}
	edit("/a", "enable", parent, true)
	if c.Effective("/a")["demo"].Command != "a" {
		t.Fatal(c)
	}
	edit("/a", "add", local, true)
	edit("/a", "disable", local, true)
	if c.Effective("/a")["demo"].Active() || c.Effective("/b")["demo"].Command != "a" {
		t.Fatal(c)
	}
	edit("/a", "enable", local, true)
	if got := c.Effective("/a")["demo"]; got.ID("demo") != local.ID("demo") || got.ID("demo") == parent.ID("demo") || got.ID("demo") == got.ID("other") {
		t.Fatal(got)
	}
	edit("/a", "remove", local, true)
	edit("", "remove", parent, true)
	edit("", "add", Server{}, false)
	edit("relative", "add", parent, false)
	edit("", "bad", parent, false)
	if len(c.Effective("/a")) != 0 {
		t.Fatal(c)
	}
	for i := range MaxServers {
		if err := c.Set("", fmt.Sprintf("s%d", i), "add", parent); err != nil {
			t.Fatal(err)
		}
	}
	edit("", "add", parent, false)
	c.Servers["too-many"] = parent
	if c.Validate() == nil {
		t.Fatal("limit")
	}
	c = Catalog{Projects: map[string]map[string]Server{"p": {}}}
	if c.Validate() == nil {
		t.Fatal("relative")
	}
	c.Projects = map[string]map[string]Server{"/p": {"hive": parent}}
	if c.Validate() == nil {
		t.Fatal("reserved")
	}
	c.Servers = map[string]Server{"a": {}}
	c.Projects = nil
	if c.Validate() == nil {
		t.Fatal("empty")
	}
}

func TestResolveNeverWritesSecrets(t *testing.T) {
	lookup := func(k string) (string, bool) { return "value-of-" + k, k == "A" }
	v := Server{Command: "echo", Env: map[string]string{"ONE": "${A}", "TWO": "${env:A}", "THREE": "${B:-fallback}"}}
	got, err := v.Resolve(lookup)
	if err != nil || got.Environment["ONE"] != "value-of-A" || got.Environment["TWO"] != "value-of-A" || got.Environment["THREE"] != "fallback" {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if string(raw) != "{}" {
		t.Fatal(string(raw))
	}
	v.Env["FOUR"] = "${MISSING}"
	if _, err = v.Resolve(lookup); err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Fatal(err)
	}
	for _, s := range []string{"${!}", "${X:-${Y}}", "${}", "abc", "${X", "${X}more"} {
		if _, err := expand(s, lookup); err == nil {
			t.Fatal(s)
		}
	}
	for _, bad := range []string{"x\x00y", strings.Repeat("x", 65537)} {
		if _, err := expand("${A}", func(string) (string, bool) { return bad, true }); err == nil {
			t.Fatal("unsafe env")
		}
	}
	v = Server{URL: "https://example.invalid/mcp", BearerEnv: "A"}
	if got, err = v.Resolve(lookup); err != nil || got.Bearer != "value-of-A" {
		t.Fatal(err)
	}
	if _, err = v.Resolve(func(string) (string, bool) { return "private\r\nvalue", true }); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	v.BearerEnv = "B"
	if _, err = v.Resolve(lookup); err == nil {
		t.Fatal("missing")
	}
	v.BearerEnv = ""
	v.OAuth = &OAuth{ClientID: "id", SecretEnv: "A", Scopes: []string{"read"}}
	if got, err = v.Resolve(lookup); err != nil || got.ClientSecret != "value-of-A" {
		t.Fatal(err)
	}
	v.Enabled = new(bool)
	if _, err = v.Resolve(lookup); err == nil {
		t.Fatal("disabled")
	}
	if _, err = (Server{}).Resolve(lookup); err == nil {
		t.Fatal("missing command")
	}
}

func TestNoRecursiveEnvironmentExpansionProperty(t *testing.T) {
	testprop.Config{Cases: 100}.Check(t, func(s string) bool {
		if strings.ContainsRune(s, 0) {
			return true
		}
		calls := 0
		got, err := expand("${NAME:-x}", func(name string) (string, bool) { calls++; return s, true })
		return err == nil && calls == 1 && (got == s || s == "" && got == "x")
	})
}
