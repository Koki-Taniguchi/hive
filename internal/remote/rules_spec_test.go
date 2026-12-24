package remote

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

//go:embed testdata/link.txt
var linkCases string

func TestLinksMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(linkCases), "\n")
	if len(rows) != 27 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		f := strings.Fields(row)
		level := AccessLevel(f[1])
		if f[0] == "cap" {
			got, err := CapPermission(level, policy.Permission(f[2]))
			if (err != nil) != (f[3] == "none") || err == nil && string(got) != f[3] {
				t.Error(row, got, err)
			}
			continue
		}
		found := false
		for op, scope := range hostOps {
			if scope == Scope(f[2]) {
				found = true
				if got := (EnvLink{Level: level}).AllowsOp(op); got != (f[3] == "1") {
					t.Error(row, op, got)
				}
			}
		}
		if !found {
			t.Error("no operation needs", f[2])
		}
	}
}
