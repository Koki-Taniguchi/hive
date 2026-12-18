package architecture_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// FUNC uses Type.Method for both pointer and value receivers. Retain the
// receiver name so that two implementations of the same port stay separate.
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return fn.Name.Name
	}
	expr := fn.Recv.List[0].Type
	for {
		switch r := ast.Unparen(expr).(type) {
		case *ast.StarExpr:
			expr = r.X
		case *ast.IndexExpr:
			expr = r.X
		case *ast.IndexListExpr:
			expr = r.X
		case *ast.Ident:
			return r.Name + "." + fn.Name.Name
		default:
			return ""
		}
	}
}

// Re-use only the production source locations. Test edits are allowed,
// and gomutator will re-run the selected mutants without its result cache.
func (r mutationReport) selectFunction(tree fs.FS, pkg, name string) ([]string, error) {
	if _, err := r.counts(pkg, false); err != nil {
		return nil, err
	}
	var ids []string
	for file, report := range r.Files {
		src, err := fs.ReadFile(tree, file)
		if err != nil || string(src) != report.Source || strings.HasSuffix(file, "_test.go") {
			return nil, fmt.Errorf("stale or invalid report for %s", file)
		}
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, file, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || functionName(fn) != name {
				continue
			}
			first, end := set.PositionFor(fn.Pos(), false), set.PositionFor(fn.End(), false)
			for _, m := range report.Mutants {
				pos := m.Location.Start
				if pos.Line < 1 || pos.Column < 1 {
					return nil, fmt.Errorf("missing location for %q", m.ID)
				}
				if pos.Line < first.Line || pos.Line == first.Line && pos.Column < first.Column ||
					pos.Line > end.Line || pos.Line == end.Line && pos.Column >= end.Column {
					continue
				}
				if _, err := hex.DecodeString(m.ID); err != nil || len(m.ID) != 16 {
					return nil, fmt.Errorf("expected a full mutant ID, got %q", m.ID)
				}
				ids = append(ids, m.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no mutations found for %q in %s (use Type.Method for a method)", name, pkg)
	}
	slices.Sort(ids)
	return ids, nil
}

func TestSelectMutationFunction(t *testing.T) {
	dest := os.Getenv("HIVE_MUTATION_SELECTION")
	if dest == "" {
		t.Skip("run make mutate-unit with PKG and FUNC to select mutants")
	}
	pkg := strings.TrimPrefix(os.Getenv("HIVE_MUTATION_PACKAGE"), "./")
	name := os.Getenv("FUNC")
	path := filepath.Join(os.Getenv("HIVE_MUTATION_CACHE"), "report", "mutation.json")
	refresh := "make mutate-unit PKG=./" + pkg
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v; first run %s", err, refresh)
	}
	var r mutationReport
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("%v; regenerate with %s", err, refresh)
	}
	ids, err := r.selectFunction(os.DirFS("../.."), pkg, name)
	if err != nil {
		t.Fatalf("%v; check the function name or regenerate with %s", err, refresh)
	}
	out, err := os.OpenFile(filepath.Join(dest, "ids"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = out.WriteString(strings.Join(ids, "\n") + "\n")
	if closeErr := out.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %s, %d mutants", pkg, name, len(ids))
}

func TestFunctionSelection(t *testing.T) {
	const src = `package p
func (a A) Run() bool { return true }
func (b *B[T]) Run() bool {
	call := func() bool { return true }
	return call()
}
func Run() bool { return false }
func (b C[X, Y]) Run() bool { return true }
`
	const file = "internal/p/p.go"
	const pkg = "internal/p"
	tree := fstest.MapFS{file: &fstest.MapFile{Data: []byte(src)}}
	js, _ := json.Marshal(src)
	const base = "000000000000000"
	var rows []string
	for _, line := range []int{8, 7, 5, 4, 2} {
		rows = append(rows, fmt.Sprintf(`{"id":"%s%d","location":{"start":{"line":%d,"column":30}},"status":"Survived"}`, base, line, line))
	}
	raw := `{"files":{"internal/p/p.go":{"source":` + string(js) + `,"mutants":[` + strings.Join(rows, ",") + `]}}}`
	read := func(data string) mutationReport {
		var r mutationReport
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := read(raw)
	for name, expected := range map[string][]string{
		"A.Run": {base + "2"}, "B.Run": {base + "4", base + "5"}, "Run": {base + "7"}, "C.Run": {base + "8"},
	} {
		got, err := r.selectFunction(tree, pkg, name)
		if err != nil || !slices.Equal(got, expected) {
			t.Error(name, got, err)
		}
	}
	for _, input := range []string{"", "missing", "A", "B[T].Run", "A.Run; B.Run"} {
		if _, err := r.selectFunction(tree, pkg, input); err == nil {
			t.Error(input)
		}
	}
	for _, bad := range []string{
		strings.ReplaceAll(raw, base+"2", "--only"),
		strings.ReplaceAll(raw, base+"2", base+"8"),
		strings.ReplaceAll(raw, `"line":2`, `"line":0`),
		strings.ReplaceAll(raw, "internal/p/", "internal/q/"),
	} {
		if _, err := read(bad).selectFunction(tree, pkg, "A.Run"); err == nil {
			t.Error(bad)
		}
	}
	tree[file].Data = []byte(src + "\n")
	if _, err := r.selectFunction(tree, pkg, "Run"); err == nil {
		t.Error("stale source")
	}
}
