package architecture_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// gomutator keeps unselected mutations as Pending in an --only report.
// Require an exact match with the requested set, including on a re-run
// after editing tests. A full report must never accept Pending.
func (r mutationReport) replay(pkg string, ids []string) (mutationCounts, map[string]int, error) {
	filtered := mutationReport{Files: make(map[string]mutationFile)}
	var all []string
	active := make(map[string]bool)
	hits := make(map[string]int)
	for file, f := range r.Files {
		var part mutationFile
		for _, m := range f.Mutants {
			all = append(all, m.ID)
			if m.Status == "Pending" {
				continue
			}
			part.Mutants = append(part.Mutants, m)
			active[m.ID] = true
			if m.Status == "Killed" {
				for _, test := range m.KilledBy {
					hits[strings.TrimPrefix(test, modulePath+"/"+pkg+"#")]++
				}
			}
		}
		filtered.Files[file] = part
	}
	n, err := filtered.counts(pkg, false)
	if err != nil {
		return n, nil, err
	}
	// ONLY also accepts unambiguous prefixes. Check against all known IDs,
	// including Pending, so a second match cannot silently change the scope.
	slices.Sort(all)
	for _, id := range ids {
		i, _ := slices.BinarySearch(all, id)
		if id == "" || i == len(all) || !strings.HasPrefix(all[i], id) ||
			i+1 < len(all) && strings.HasPrefix(all[i+1], id) || !active[all[i]] {
			return n, nil, fmt.Errorf("missing, repeated or ambiguous replay ID %q", id)
		}
		delete(active, all[i])
	}
	if len(active) > 0 {
		return n, nil, fmt.Errorf("unexpected replay IDs %v", slices.Sorted(maps.Keys(active)))
	}
	return n, hits, nil
}

func TestMutationReplay(t *testing.T) {
	file := os.Getenv("HIVE_MUTATION_REPLAY")
	if file == "" {
		t.Skip("run make mutate-unit with FUNC or ONLY")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var r mutationReport
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	pkg := strings.TrimPrefix(os.Getenv("HIVE_MUTATION_PACKAGE"), "./")
	n, hits, err := r.replay(pkg, strings.Fields(os.Getenv("HIVE_MUTATION_IDS")))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s replay, %s", pkg, n)
	for _, test := range slices.Sorted(maps.Keys(hits)) {
		t.Logf("%s detected %d", test, hits[test])
	}
}

func TestReplayOnlyCountsRequestedResults(t *testing.T) {
	const pkg = "internal/queue"
	const prefix = modulePath + "/" + pkg + "#"
	report := mutationReport{Files: map[string]mutationFile{
		pkg + "/state.go": {Mutants: []mutant{
			{ID: "ab1", Status: "Pending", CoveredBy: []string{prefix + "TestA"}},
			{ID: "ab2", Status: "Killed", KilledBy: []string{prefix + "TestA", prefix + "TestB"}},
			{ID: "c23", Status: "Survived", CoveredBy: []string{prefix + "TestC"}},
			{ID: "d23", Status: "Timeout"},
			{ID: "ea4", Status: "Killed", KilledBy: []string{prefix + "TestB"}},
			{ID: "fff", Status: "Killed"},
		}},
	}}
	valid := []string{"f", "c", "ea", "ab2", "d"}
	n, hits, err := report.replay(pkg, valid)
	if err != nil || n != (mutationCounts{total: 5, killed: 3, unnamed: 1, survived: 1, timeout: 1}) ||
		!maps.Equal(hits, map[string]int{"TestA": 1, "TestB": 2}) {
		t.Fatal(n, hits, err)
	}
	for _, bad := range [][]string{
		nil, valid[1:], append(slices.Clone(valid), "ab1"),
		{"f", "c", "ea", "ab", "d"}, {"f", "c", "ea", "ab2", "ff"},
		{"f", "c", "ea", "z", "d"}, {"f", "c", "ea", "", "d"},
	} {
		if _, _, err := report.replay(pkg, bad); err == nil {
			t.Error("accepted mismatched selection", bad)
		}
	}
	if _, err := report.counts(pkg, false); err == nil {
		t.Fatal("Pending accepted in complete report")
	}
	for _, name := range []string{prefix, modulePath + "/internal/host#TestQueue"} {
		report.Files[pkg+"/state.go"].Mutants[1].KilledBy = []string{name}
		if _, _, err := report.replay(pkg, valid); err == nil {
			t.Error("accepted invalid attribution", name)
		}
	}
}
