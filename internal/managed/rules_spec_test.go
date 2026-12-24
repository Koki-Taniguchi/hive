package managed

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

//go:embed testdata/ceiling.txt
var ceilingCases string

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
