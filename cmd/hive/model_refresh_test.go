package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type observedCheck struct {
	usecase.ModelCache
	before, acquired, proceed chan struct{}
}

func (o observedCheck) WithCheck(ctx context.Context, key models.Scope, run func(*models.Check) error) error {
	if o.before != nil {
		close(o.before)
	}
	return o.ModelCache.WithCheck(ctx, key, func(last *models.Check) error {
		if o.acquired != nil {
			close(o.acquired)
			select {
			case <-o.proceed:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return run(last)
	})
}

func TestAutomaticCatalogAcrossClients(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Setenv("HIVE_MANAGED_POLICY", "")
	dir, _ := home()
	db, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	install := func(model string) {
		t.Helper()
		script := `#!/bin/sh
test "$*" = models || exit 5
echo probe >> "$HOME/probes"
echo "` + model + `-high Example (High)"
`
		if err := os.WriteFile(filepath.Join(w.bin, "agy"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	install("sample-1")
	first := localService(db, dir, "")
	if v, err := first.CheckModels(ctx, w.dir, "agy", false); err != nil || v.Refresh != "updated" || v.Options[1].ID != "sample-1" {
		t.Fatal(v, err)
	}
	second := localService(db, dir, "")
	if v, err := second.CheckModels(ctx, w.dir, "agy", false); err != nil || v.Refresh != "" || v.Options[1].ID != "sample-1" {
		t.Fatal(v, err)
	}
	install("sample-222")
	acquired, attempting, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	first.ModelCache = observedCheck{ModelCache: first.ModelCache, acquired: acquired, proceed: release}
	second.ModelCache = observedCheck{ModelCache: second.ModelCache, before: attempting}
	results := make(chan models.Catalog, 2)
	go func() {
		v, err := first.CheckModels(ctx, w.dir, "agy", false)
		if err != nil {
			t.Error(err)
		}
		results <- v
	}()
	select {
	case <-acquired:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() {
		v, err := second.Models(ctx, w.dir, "agy", true)
		if err != nil {
			t.Error(err)
		}
		results <- v
	}()
	select {
	case <-attempting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if v, err := second.Models(ctx, w.dir, "agy", false); err != nil || v.Options[1].ID != "sample-1" {
		t.Fatal(v, err)
	}
	close(release)
	for range 2 {
		if v := <-results; v.Refresh != "updated" || v.Options[1].ID != "sample-222" {
			t.Fatal(v)
		}
	}
	for _, policy := range []string{`{"version":1,"denied_providers":["agy"]}`, "invalid"} {
		if err := os.WriteFile(filepath.Join(dir, "managed-policy.json"), []byte(policy), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := first.CheckModels(ctx, w.dir, "agy", true); err == nil {
			t.Fatal("managed policy ignored")
		}
	}
	b, err := os.ReadFile(filepath.Join(w.dir, "probes"))
	if err != nil || strings.Count(string(b), "probe") != 2 {
		t.Fatal("duplicate discovery", string(b), err)
	}
}
