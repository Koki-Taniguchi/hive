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

func TestModule(t *testing.T) {
	root := filepath.Join("..", "..")
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(strings.Fields(string(b)), []string{"module", "hive", "go", "1.27.5"}) {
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
		"policy": nil, "history": nil, "upgrade": nil, "domain/tx": nil,
		"agent": {"policy"}, "domain": {"agent", "policy"},
		"domain/repository": {"domain", "domain/tx", "policy"},
		"usecase":           {"domain", "domain/repository", "domain/tx", "agent", "policy", "history"},
		"provider":          {"agent", "policy"},
		"host":              {"agent", "domain", "usecase"},
		"terminal":          {"agent", "domain", "host", "policy", "usecase"},
		"infra/ipc":         {"agent", "domain", "domain/tx", "host"},
		"infra/stdio":       {"provider"},
		"infra/journal":     {"domain", "domain/repository", "domain/tx", "policy"},
		"infra/updater":     {"upgrade"},
	}
	set := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		pkg := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "../")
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
			if name, local := strings.CutPrefix(imp, "hive/internal/"); local {
				if !slices.Contains(allowed, name) {
					t.Errorf("%s must not import %s", path, imp)
				}
				continue
			}
			root, _, _ := strings.Cut(imp, "/")
			if strings.Contains(root, ".") || root == "C" {
				t.Errorf("non-standard dependency %s", imp)
			}
			if !strings.HasPrefix(pkg, "infra/") && pkg != "terminal" && slices.Contains([]string{"os", "net", "syscall", "database", "unsafe"}, root) {
				t.Errorf("%s crosses the I/O boundary with %s", path, imp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
