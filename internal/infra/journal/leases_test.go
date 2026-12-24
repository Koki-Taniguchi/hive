package journal

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Compare two independent handles with cases exported by the Lean model.
// Multi-process tests in cmd/hive exercise the actual executable boundary.
func TestLeaseModel(t *testing.T) {
	data, err := os.ReadFile("testdata/leases.txt")
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(rows) != 7 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		t.Run(row, func(t *testing.T) {
			var users int
			var updating, alone, mayUse, mayUpgrade, mayHold bool
			if _, err := fmt.Sscan(row, &users, &updating, &alone, &mayUse, &mayUpgrade, &mayHold); err != nil {
				t.Fatal(err)
			}
			dir := testHome(t)
			a, b := openTest(t, dir), openTest(t, dir)
			ctx := t.Context()
			for range users {
				unlock, ok, err := a.TryUseProvider(ctx, "claude")
				if err != nil || !ok {
					t.Fatal(err)
				}
				defer unlock()
			}
			if updating {
				unlock, ok, err := a.TryInstall(ctx, "claude")
				if err != nil || !ok {
					t.Fatal(err)
				}
				defer unlock()
			}
			if alone {
				unlock, ok, err := a.TryUpgrade(ctx, "claude")
				if err != nil || !ok {
					t.Fatal(err)
				}
				defer unlock()
			}
			release, ok, err := b.TryUseProvider(ctx, "claude")
			if err != nil || ok != mayUse {
				t.Fatal("use", ok, err)
			}
			if ok {
				release()
				release()
			}
			release, ok, err = b.TryInstall(ctx, "claude")
			if err != nil || ok != mayUpgrade {
				t.Fatal("update", ok, err)
			}
			if ok {
				defer release()
			}
			release, ok, err = b.TryUpgrade(ctx, "claude")
			if err != nil || ok != mayHold {
				t.Fatal("hold", ok, err)
			}
			if ok {
				defer release()
			}
			for _, try := range []func(context.Context, string) (func(), bool, error){b.TryInstall, b.TryUpgrade} {
				release, ok, err = try(ctx, "codex")
				if err != nil || !ok {
					t.Fatal("independent CLI blocked", err)
				}
				release()
			}
		})
	}
}
