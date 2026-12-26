// Package architecture checks dependency direction without third-party linters.
package architecture_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/Koki-Taniguchi/hive"

func TestModule(t *testing.T) {
	root := filepath.Join("..", "..")
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(strings.Fields(string(b)), []string{"module", modulePath, "go", "1.27.5"}) {
		t.Fatal("expected stdlib-only Go 1.27.5 module")
	}
	if _, err := os.Stat(filepath.Join(root, "go.sum")); !os.IsNotExist(err) {
		t.Fatal("unexpected go.sum")
	}
}

func TestDependencyDirection(t *testing.T) {
	// The composition root wires these together. Core packages cannot reach
	// through an interface to acquire a file lock or launch a command themselves.
	deps := map[string][]string{
		"mention": nil, "lineinput": nil, "activity": nil, "check": nil, "policy": nil, "history": {"activity", "mention"}, "upgrade": nil, "domain/tx": nil, "queue": nil, "catalog": nil, "memory": nil, "mcpconfig": nil, "meter": nil, "models": nil, "transcript": nil,
		"schedule": nil, "webhook": nil, "prwatch": nil, "service": nil, "guardian": nil,
		"remote": {"policy"}, "extmcp": {"remote"}, "managed": {"domain", "policy"}, "shell": {"policy", "managed"},
		"workflow": nil, "acpclient": {"policy"}, "memimport": {"memory"}, "skills": nil,
		"agent": {"policy", "meter", "activity", "models"}, "domain": {"agent", "policy", "catalog", "history", "models", "mention"},
		"domain/repository": {"domain", "domain/tx", "policy", "queue"},
		"usecase":           {"activity", "domain", "domain/repository", "domain/tx", "agent", "guardian", "policy", "history", "queue", "catalog", "memory", "meter", "models", "skills", "transcript", "mention"},
		"provider":          {"agent", "domain", "policy", "meter", "activity", "models"},
		"mcp":               {"agent", "policy", "domain"},
		"host":              {"activity", "agent", "domain", "usecase", "catalog", "meter", "models"},
		"terminal":          {"lineinput", "activity", "agent", "check", "domain", "guardian", "host", "policy", "shell", "usecase", "catalog", "meter", "models", "mention"},
		"infra/upstream":    {"infra/private", "mcpconfig", "agent", "infra/mcphttp", "infra/mcpauth"},
		"infra/mcpauth":     {"infra/private", "mcpconfig"},
		"infra/mcphttp":     {"mcpconfig"},
		"infra/native":      {"transcript", "catalog"},
		"infra/mentionfs":   {"mention"},
		"infra/modelcache":  {"infra/private", "models"},
		"infra/private":     nil,
		"infra/tty":         nil,
		"infra/ipc":         {"activity", "agent", "domain", "domain/tx", "host"},
		"gitview":           {"domain"},
		"infra/gitwork":     {"domain", "gitview", "infra/private", "usecase"},
		"infra/mcpdir":      {"agent", "mcpconfig", "policy", "infra/private"},
		"infra/stdio":       {"provider", "agent", "infra/private"},
		"infra/journal":     {"domain", "domain/repository", "domain/tx", "policy", "queue"},
		"teststore":         {"domain", "domain/repository", "domain/tx", "policy", "queue"},
		"testprop":          nil,
		"infra/updater":     {"upgrade"},
		"infra/scm":         {"prwatch"},
		"infra/automation":  {"catalog", "domain", "host", "infra/private", "policy", "prwatch", "queue", "schedule", "usecase", "webhook"},
		"infra/sysservice":  {"domain", "domain/tx", "host", "infra/journal", "infra/private", "service"},
		"infra/remote":      {"catalog", "extmcp", "host", "infra/private", "policy", "remote", "usecase"},
		"infra/managed":     {"managed"},
		"infra/workflows":   {"infra/automation", "infra/private", "shell", "workflow"},
		"infra/acpstore":    {"acpclient", "infra/private"},
		"infra/memimport":   {"domain", "host", "infra/native", "memimport", "shell", "transcript", "usecase"},
		"infra/skillsfs":    {"skills", "infra/private"},
		"infra/checks":      {"check", "infra/private", "shell"},
		"infra/shell":       {"shell"},
	}
	// Fixtures may construct inputs for a port without the production package
	// depending on those constructors. Do not allow a test to reach up a layer.
	fixtures := map[string][]string{
		"host":      {"policy", "queue", "teststore"},
		"usecase":   {"teststore"},
		"teststore": {"agent"},
	}
	set := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		pkg := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "../")
		unit := !strings.HasPrefix(pkg, "infra/") && pkg != "architecture"
		test := strings.HasSuffix(path, "_test.go")
		if test && !unit {
			return nil
		}
		allowed, ok := deps[pkg]
		if !ok {
			t.Errorf("declare dependencies of %s", pkg)
		}
		file, err := parser.ParseFile(set, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, v := range file.Imports {
			imp, err := strconv.Unquote(v.Path.Value)
			if err != nil {
				return err
			}
			// Only the explicit journaltest build may give application tests disk access.
			if pkg == "teststore" && d.Name() == "journal.go" && (imp == "os" || imp == modulePath+"/internal/infra/journal") {
				continue
			}
			if name, local := strings.CutPrefix(imp, modulePath+"/internal/"); local {
				if !slices.Contains(allowed, name) && !(test && (pkg == name || name == "testprop" || slices.Contains(fixtures[pkg], name))) {
					t.Errorf("%s must not import %s", path, imp)
				}
				continue
			}
			root, _, _ := strings.Cut(imp, "/")
			if unit && imp == "testing/quick" && pkg != "testprop" {
				t.Errorf("%s must use testprop for repeatable property inputs", path)
			}
			if strings.Contains(root, ".") || root == "C" {
				t.Errorf("non-standard dependency %s", imp)
			}
			if unit && imp != "net/url" && (imp == "io/ioutil" || slices.Contains([]string{"os", "net", "syscall", "database", "unsafe", "plugin"}, root)) {
				t.Errorf("%s crosses the I/O boundary with %s", path, imp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
