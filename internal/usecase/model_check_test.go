package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

func TestModelChecksHonorHourRevisionAndCommand(t *testing.T) {
	now := time.Unix(10000, 0).UTC()
	var calls int
	revision := "first"
	s, cache := modelService(t, func(context.Context) ([]models.Option, error) {
		calls++
		return []models.Option{{ID: revision, Label: "Live"}}, nil
	})
	s.ModelRevision = func(p string) (string, error) {
		if p != "codex" {
			t.Fatal(p)
		}
		return revision, nil
	}
	s.Now = func() time.Time { return now }
	check := func(want int, requested bool) {
		t.Helper()
		v, err := s.CheckModels(t.Context(), "/project", "codex", requested)
		if err != nil || calls != want || cache.stores != want || v.Source != "cache" || v.Options[1].ID != revision {
			t.Fatal(v, calls, cache.stores, err)
		}
	}
	check(1, false)
	now = now.Add(time.Hour - time.Nanosecond)
	check(1, false)
	now = now.Add(time.Nanosecond)
	check(2, false)
	now = now.Add(time.Second)
	revision = "new"
	check(3, false)
	check(4, true)
	if v, err := s.Models(t.Context(), "/p", "codex", true); err != nil || v.Refresh != "updated" || calls != 5 {
		t.Fatal(v, err, calls)
	}
	check(5, false)
	cache.data = models.Snapshot{}
	check(6, false)
	// A backwards clock correction cannot defer discovery indefinitely.
	cache.check.Finished = now.Add(3 * time.Hour)
	check(7, false)
	// No revision check on the offline path.
	s.ModelRevision = func(string) (string, error) { t.Fatal("started check"); return "", nil }
	if _, err := s.Models(t.Context(), "/p", "codex", false); err != nil || calls != 7 {
		t.Fatal(err, calls)
	}
}

func TestModelCheckFallbackAndRetry(t *testing.T) {
	for _, empty := range []bool{false, true} {
		now := time.Unix(10000, 0).UTC()
		revision := "v2"
		var calls int
		s, cache := modelService(t, func(context.Context) ([]models.Option, error) {
			calls++
			if calls == 4 {
				return []models.Option{{ID: "fixed", Label: "New"}}, nil
			}
			if empty {
				return nil, nil
			}
			return nil, errors.New("private response")
		})
		cache.data = models.Snapshot{At: now.Add(-time.Hour), Options: []models.Option{{ID: "old", Label: "Old"}}}
		s.ModelRevision = func(string) (string, error) { return revision, nil }
		s.Now = func() time.Time { return now }
		check := func(want int, requested bool, id string) {
			t.Helper()
			got, err := s.CheckModels(t.Context(), "/p", "claude", requested)
			if err != nil || calls != want || got.Options[1].ID != id {
				t.Fatal(empty, got, calls, err)
			}
		}
		check(1, false, "old")
		gap := 5 * time.Minute
		if empty {
			gap = time.Hour
		}
		now = now.Add(gap - time.Nanosecond)
		check(1, false, "old")
		now = now.Add(time.Nanosecond)
		check(2, false, "old")
		check(3, true, "old")
		if cache.stores != 0 {
			t.Fatal("overwrote the last good list")
		}
		revision = "v3"
		check(4, false, "fixed")
		check(4, false, "fixed")
	}
}

func TestModelCheckSkipsMissingDisabledAndBusyProviders(t *testing.T) {
	s, m := modelService(t, func(context.Context) ([]models.Option, error) { t.Fatal("started a probe"); return nil, nil })
	s.Settings = func() (domain.Settings, error) {
		return domain.Settings{Projects: map[string]domain.Preferences{"/off": {Providers: map[string]domain.ProviderPreferences{"pi": {Enabled: new(false)}}}}}, nil
	}
	s.ModelRevision = func(string) (string, error) { t.Fatal("inspected disabled provider"); return "", nil }
	if v, err := s.CheckModels(t.Context(), "/off", "pi", true); err != nil || v.Refresh != "disabled" {
		t.Fatal(v, err)
	}
	s.ModelRevision = func(string) (string, error) { return "", nil }
	if v, err := s.CheckModels(t.Context(), "/on", "pi", true); err != nil || v.Refresh != "not_installed" {
		t.Fatal(v, err)
	}
	s.ModelRevision = func(string) (string, error) { return "", errStorage }
	if _, err := s.CheckModels(t.Context(), "/on", "pi", true); !errors.Is(err, errStorage) {
		t.Fatal(err)
	}
	s.ModelRevision = func(string) (string, error) { return "v1", nil }
	s = inject(s, "upgrade", 1)
	if v, err := s.CheckModels(t.Context(), "/on", "pi", true); err != nil || v.Refresh != "busy" || !m.check.Finished.IsZero() {
		t.Fatal(v, err, m.check)
	}
}
