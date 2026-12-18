package architecture_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

type mutant struct {
	Location            struct{ Start struct{ Line, Column int } }
	ID, Status          string
	KilledBy, CoveredBy []string
}

type mutationFile struct {
	Source  string
	Mutants []mutant
}

type mutationReport struct {
	Files map[string]mutationFile
}

type mutationCounts struct {
	total, killed, unnamed, timeout, survived, uncovered int
}

func (m mutationCounts) String() string {
	return fmt.Sprintf("%d/%d killed (%.2f%%, %d without a named test), %d timeout, %d survived, %d uncovered",
		m.killed, m.total, 100*float64(m.killed)/float64(m.total), m.unnamed, m.timeout, m.survived, m.uncovered)
}

func (m *mutationCounts) add(other mutationCounts) {
	m.total += other.total
	m.killed += other.killed
	m.unnamed += other.unnamed
	m.timeout += other.timeout
	m.survived += other.survived
	m.uncovered += other.uncovered
}

// gomutator's score includes timeouts. The strict suite requires a Killed
// result from this package alone. Process failures may have no killedBy.
func countMutants(pkg string, data []byte, strict bool) (mutationCounts, error) {
	var r mutationReport
	if err := json.Unmarshal(data, &r); err != nil {
		return mutationCounts{}, err
	}
	return r.counts(pkg, strict)
}

func (r mutationReport) counts(pkg string, strict bool) (mutationCounts, error) {
	var n mutationCounts
	seen := map[string]bool{}
	for file, source := range r.Files {
		if path.Dir(file) != pkg {
			return n, fmt.Errorf("unexpected package in %s", file)
		}
		for _, m := range source.Mutants {
			if m.ID == "" || seen[m.ID] {
				return n, fmt.Errorf("missing or repeated mutant ID %q in %s", m.ID, file)
			}
			seen[m.ID] = true
			for _, tests := range [][]string{m.KilledBy, m.CoveredBy} {
				for _, test := range tests {
					if name, ok := strings.CutPrefix(test, modulePath+"/"+pkg+"#"); !ok || name == "" {
						return n, fmt.Errorf("%s: outside test %q", m.ID, test)
					}
				}
			}
			if strict && m.Status != "Killed" {
				return n, fmt.Errorf("%s: %s, rerun with make mutate-unit PKG=./%s ONLY=%s", file, m.Status, pkg, m.ID)
			}
			switch m.Status {
			case "Killed":
				n.killed++
				if len(m.KilledBy) == 0 {
					n.unnamed++
				}
			case "Survived":
				n.survived++
			case "NoCoverage":
				n.uncovered++
			case "Timeout":
				n.timeout++
			default:
				return n, fmt.Errorf("%s: unexpected status %q for %s", file, m.Status, m.ID)
			}
			n.total++
		}
	}
	if n.total == 0 {
		return n, fmt.Errorf("no mutants reported for %s", pkg)
	}
	return n, nil
}

func TestStrictMutations(t *testing.T) { checkMutations(t, true) }
func TestMutationSummary(t *testing.T) { checkMutations(t, false) }

func checkMutations(t *testing.T, strict bool) {
	t.Helper()
	root := os.Getenv("HIVE_MUTATION_REPORTS")
	if root == "" {
		t.Skip("run make mutate or make mutate-all to collect isolated reports")
	}
	packages := strings.Fields(os.Getenv("HIVE_MUTATION_PACKAGES"))
	if len(packages) == 0 {
		t.Fatal("missing package list")
	}
	var total mutationCounts
	for _, pkg := range packages {
		name := strings.TrimPrefix(pkg, "./internal/")
		data, err := os.ReadFile(filepath.Join(root, name, "report", "mutation.json"))
		if err != nil {
			t.Fatal(err)
		}
		n, err := countMutants("internal/"+name, data, strict)
		if err != nil {
			t.Fatal(err)
		}
		total.add(n)
		if !strict {
			t.Logf("%-12s %s", name, n)
		}
	}
	t.Logf("%d isolated packages, %s", len(packages), total)
}

func TestMutationSummaryKeepsTimeoutsSeparate(t *testing.T) {
	pkg := "internal/queue"
	const data = `{"files":{"internal/queue/state.go":{"mutants":[{"id":"A","status":"Killed"},{"id":"B","status":"Survived"},{"id":"C","status":"NoCoverage"},{"id":"D","status":"Timeout"}]}}}`
	n, err := countMutants(pkg, []byte(data), false)
	if err != nil {
		t.Fatal(err)
	}
	var total mutationCounts
	total.add(n)
	total.add(n)
	if total.String() != "2/8 killed (25.00%, 2 without a named test), 2 timeout, 2 survived, 2 uncovered" {
		t.Fatal(total)
	}
	if _, err := countMutants(pkg, []byte(strings.Replace(data, "Timeout", "CompileError", 1)), false); err == nil {
		t.Fatal("unexpected state")
	}
}

func TestLocalKillsChecksReportScopeAndOutcome(t *testing.T) {
	const local = modulePath + "/internal/queue#TestPause"
	const other = modulePath + "/internal/host#TestQueue"
	const valid = `{"files":{"internal/queue/state.go":{"mutants":[{"id":"m1","status":"Killed","killedBy":["` + local + `"]},{"id":"m2","status":"Killed","coveredBy":["` + local + `"]}]}}}`
	if n, err := countMutants("internal/queue", []byte(valid), true); err != nil || n.killed != 2 || n.unnamed != 1 {
		t.Fatal(n, err)
	}
	for _, bad := range []string{
		"{", "{}", strings.Replace(valid, "state.go", "sub/state.go", 1),
		strings.Replace(valid, "m1", "", 1), strings.Replace(valid, "m2", "m1", 1),
		strings.Replace(valid, "Killed", "Timeout", 1), strings.Replace(valid, "Killed", "Survived", 1),
		strings.Replace(valid, local, other, 1), strings.Replace(valid, `"coveredBy":["`+local, `"coveredBy":["`+other, 1),
	} {
		if _, err := countMutants("internal/queue", []byte(bad), true); err == nil {
			t.Error(bad)
		}
	}
}
