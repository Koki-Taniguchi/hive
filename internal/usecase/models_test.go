package usecase_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type modelCache struct {
	check             models.Check
	key               models.Scope
	loads, stores     int
	loadErr, storeErr error
	data, submitted   models.Snapshot
}

func (m *modelCache) WithCheck(_ context.Context, _ models.Scope, run func(*models.Check) error) error {
	return run(&m.check)
}

func (m *modelCache) Load(scope models.Scope) (models.Snapshot, error) {
	m.loads++
	m.key = scope
	return m.data, m.loadErr
}

func (m *modelCache) Store(_ context.Context, scope models.Scope, v models.Snapshot) (models.Snapshot, error) {
	m.stores++
	m.key, m.submitted = scope, v
	if !m.data.At.After(v.At) {
		m.data = v
	}
	return m.data, m.storeErr
}

func modelService(t *testing.T, read func(context.Context) ([]models.Option, error)) (*usecase.Service, *modelCache) {
	s := open(t, newStore(t), nil)
	m := &modelCache{}
	s.ModelCache = m
	s.Agents = registryFunc(func(p, id string) (agent.Connection, error) {
		if id != "" {
			t.Fatal("requested a turn model", id)
		}
		return agent.Connection{Target: policy.Target{Provider: p, Profile: "profile"}, ReadModels: read}, nil
	})
	return s, m
}

func TestModelReadIsOfflineUntilRequested(t *testing.T) {
	var calls int
	var s *usecase.Service
	var cache *modelCache
	plain := models.Option{ID: "sample", Label: "CLI label"}
	s, cache = modelService(t, func(ctx context.Context) ([]models.Option, error) {
		calls++
		// No writable or read-only turn transaction spans the probe.
		if err := s.Tx.RunWritable(ctx, func(tx.WritableTx) error { return nil }); err != nil {
			t.Fatal(err)
		}
		return []models.Option{plain}, nil
	})
	s.Settings = func() (domain.Settings, error) {
		return domain.Settings{Projects: map[string]domain.Preferences{"/p": {Provider: "pi", Providers: map[string]domain.ProviderPreferences{"pi": {Models: map[string]string{"sample": "Override"}}}}}}, nil
	}
	scope := models.Scope{Provider: "pi", Profile: "profile"}
	before, e := s.Models(t.Context(), "/p", "", false)
	if e != nil || calls != 0 || cache.key != scope || cache.loads != 1 || cache.stores != 0 || before.Refresh != "" || before.Source != "bundled" || before.Provider != "pi" || before.Options[len(before.Options)-1].Label != "Override" {
		t.Fatal(before, e, cache, calls)
	}
	got, e := s.Models(t.Context(), "/p", "", true)
	want := []models.Option{{ID: "Default", Label: "Provider default"}, {ID: "sample", Label: "Override"}}
	if e != nil || calls != 1 || got.Refresh != "updated" || got.Source != "cache" || got.Provider != "pi" || got.At != time.Unix(7, 0).UTC() || !reflect.DeepEqual(got.Options, want) {
		t.Fatal(got, e, calls)
	}
	if cache.key != scope || cache.loads != 1 || cache.stores != 1 || !reflect.DeepEqual(cache.submitted.Options, []models.Option{plain}) {
		t.Fatal(cache)
	}
	got, e = s.Models(t.Context(), "/other", "pi", false)
	if e != nil || calls != 1 || got.Refresh != "" || !reflect.DeepEqual(got.Options[1], plain) || cache.loads != 2 {
		t.Fatal(got, e, calls)
	}
}

func TestRefreshUsesTheNewerSnapshotReturnedByStorage(t *testing.T) {
	s, m := modelService(t, func(context.Context) ([]models.Option, error) { return []models.Option{{ID: "old", Label: "Old"}}, nil })
	m.data = models.Snapshot{At: time.Unix(8, 0), Options: []models.Option{{ID: "new", Label: "New"}}}
	got, err := s.Models(t.Context(), "/p", "claude", true)
	if err != nil || got.At != m.data.At || got.Options[1].ID != "new" || m.submitted.Options[0].ID != "old" || m.key.Provider != "claude" || m.key.Profile != "profile" {
		t.Fatal(got, err, m)
	}
}
func TestUnsuccessfulModelRefreshPreservesOldChoices(t *testing.T) {
	for _, state := range []string{"unsupported", "not_installed", "unavailable", "no_data", "invalid", "busy", "disabled"} {
		t.Run(state, func(t *testing.T) {
			var calls int
			read := func(context.Context) ([]models.Option, error) {
				calls++
				switch state {
				case "not_installed":
					return nil, errors.Join(errors.New("private"), agent.ErrNotInstalled)
				case "unavailable":
					return []models.Option{{ID: "partial", Label: "Partial"}}, errors.New("private")
				case "no_data":
					return nil, nil
				case "invalid":
					return []models.Option{{ID: "bad", Label: "\x1b"}}, nil
				}
				t.Fatal("unexpected request")
				return nil, nil
			}
			expected := 1
			if state == "unsupported" {
				read = nil
				expected = 0
			}
			s, cache := modelService(t, read)
			cache.data = models.Snapshot{At: time.Unix(1, 0), Options: []models.Option{{ID: "old", Label: "Old"}}}
			switch state {
			case "busy":
				s = inject(s, "upgrade", 1)
				expected = 0
			case "disabled":
				expected = 0
				s.Settings = func() (domain.Settings, error) {
					return domain.Settings{Defaults: domain.Preferences{Providers: map[string]domain.ProviderPreferences{"codex": {Enabled: new(bool)}}}}, nil
				}
			}
			got, e := s.Models(t.Context(), "/p", "codex", true)
			want := models.Build("codex", cache.data, nil)
			want.Refresh = state
			if e != nil || calls != expected || cache.stores != 0 || cache.loads != 1 || !reflect.DeepEqual(got, want) {
				t.Fatal(got, e, calls, cache)
			}
		})
	}
}
func TestModelQueryFailureHasNoPartialResponse(t *testing.T) {
	for _, kind := range []string{"cancelled", "settings", "resolve", "provider", "profile", "no_cache", "lock", "load", "store", "late_abort"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls, wantCalls := 0, 0
			s, m := modelService(t, func(context.Context) ([]models.Option, error) {
				calls++
				if kind == "late_abort" {
					cancel()
				}
				return []models.Option{{ID: "x", Label: "Model"}}, nil
			})
			expected := errStorage
			stores, loads := 0, 0
			switch kind {
			case "cancelled":
				s.Agents = registryFunc(func(string, string) (agent.Connection, error) {
					t.Fatal("resolved a cancelled request")
					return agent.Connection{}, nil
				})
				cancel()
				expected = context.Canceled
			case "settings":
				s.Settings = func() (domain.Settings, error) { return domain.Settings{}, errStorage }
				expected = domain.ErrSettings
			case "resolve", "provider", "profile":
				s.Agents = registryFunc(func(p, m string) (agent.Connection, error) {
					switch kind {
					case "provider":
						return agent.Connection{Target: policy.Target{Provider: "agy", Profile: "p"}}, nil
					case "profile":
						return agent.Connection{Target: policy.Target{Provider: p}}, nil
					default:
						return agent.Connection{}, errStorage
					}
				})
				if kind != "resolve" {
					expected = usecase.ErrChanged
				}
			case "no_cache":
				s.ModelCache = nil
			case "lock":
				s = inject(s, "use", 1)
			case "load":
				m.loadErr = errStorage
				loads = 1
			case "store":
				m.storeErr = errStorage
				wantCalls = 1
				stores = 1
			case "late_abort":
				expected = context.Canceled
				wantCalls = 1
			}
			got, err := s.Models(ctx, "/p", "pi", kind != "load")
			if err == nil || kind != "no_cache" && !errors.Is(err, expected) || !reflect.DeepEqual(got, models.Catalog{}) || calls != wantCalls || m.stores != stores || m.loads != loads {
				t.Fatal(got, err, calls, m)
			}
		})
	}
}
