package usecase

import (
	"context"
	"errors"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

// ModelCache holds replaceable profile metadata. Store returns the winner
// when a newer refresh committed first. The separate discovery lock never
// blocks readers of the snapshot.
type ModelCache interface {
	Load(models.Scope) (models.Snapshot, error)
	Store(context.Context, models.Scope, models.Snapshot) (models.Snapshot, error)
	WithCheck(context.Context, models.Scope, func(*models.Check) error) error
}

type discovery uint8

const (
	offline discovery = iota
	manual
	scheduled
	onCommand
)

// Models never starts an external command for a normal picker. A failed
// refresh reports a short reason and leaves the previous choices available.
func (s *Service) Models(ctx context.Context, project, provider string, refresh bool) (models.Catalog, error) {
	mode := offline
	if refresh {
		mode = manual
	}
	return s.modelCatalog(ctx, project, provider, mode)
}

// CheckModels is a background request. Opening a picker or the team roster
// explicitly asks for new data, independently of the periodic deadline.
func (s *Service) CheckModels(ctx context.Context, project, provider string, requested bool) (models.Catalog, error) {
	mode := scheduled
	if requested {
		mode = onCommand
	}
	return s.modelCatalog(ctx, project, provider, mode)
}

func (s *Service) modelCatalog(ctx context.Context, project, provider string, mode discovery) (models.Catalog, error) {
	if err := ctx.Err(); err != nil {
		return models.Catalog{}, err
	}
	cfg, bad := s.settings()
	if bad {
		return models.Catalog{}, domain.ErrSettings
	}
	choice := cfg.Choose(project, provider)
	c, err := s.Agents.Resolve(choice.Provider, "")
	if err != nil {
		return models.Catalog{}, err
	}
	if c.Target.Provider != choice.Provider || c.Target.Profile == "" {
		return models.Catalog{}, ErrChanged
	}
	if s.ModelCache == nil {
		return models.Catalog{}, errors.New("model cache is not configured")
	}
	key := models.Scope{Provider: c.Target.Provider, Profile: c.Target.Profile}
	var snapshot models.Snapshot
	var state string
	if mode != offline {
		if choice.Disabled {
			if err := s.disabled(choice.Provider); !errors.Is(err, ErrProviderDisabled) {
				return models.Catalog{}, err
			}
			state = "disabled"
		} else {
			state, snapshot, err = s.refreshModels(ctx, c, key, mode)
		}
	}
	if err == nil && snapshot.At.IsZero() {
		snapshot, err = s.ModelCache.Load(key)
	}
	if err != nil {
		return models.Catalog{}, err
	}
	out := models.Build(key.Provider, snapshot, cfg.ModelNames(project, key.Provider))
	out.Refresh = state
	return out, nil
}

// An empty list can be a valid answer for an unconfigured account. Check it
// hourly. Retry transient failures sooner, retaining the last good snapshot.
func recentModelCheck(last models.Check, now time.Time) bool {
	age := now.Sub(last.Finished)
	if age < 0 || last.Finished.IsZero() {
		return false
	}
	switch last.Result {
	case "updated", "no_data":
		return age < time.Hour
	case "invalid", "unavailable", "not_installed", "unsupported":
		return age < 5*time.Minute
	}
	return false
}

func (s *Service) refreshModels(ctx context.Context, c agent.Connection, key models.Scope, mode discovery) (string, models.Snapshot, error) {
	started := s.Now().UTC()
	var state, revision string
	var snapshot models.Snapshot
	if s.ModelRevision != nil {
		var err error
		revision, err = s.ModelRevision(key.Provider)
		if err != nil {
			return "", snapshot, err
		}
	}
	if mode != manual && revision == "" {
		return "not_installed", snapshot, nil
	}
	err := s.ModelCache.WithCheck(ctx, key, func(last *models.Check) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		same := revision != "" && last.Revision == revision
		// Share a probe completed while we waited for another client.
		if same && last.Finished.After(started) && !last.Finished.After(s.Now()) {
			state = last.Result
			return nil
		}
		if same && mode == scheduled && recentModelCheck(*last, started) {
			if last.Result != "updated" {
				return nil
			}
			previous, err := s.ModelCache.Load(key)
			if err != nil {
				return err
			}
			// A manually removed or damaged snapshot needs a new lookup.
			if previous.Valid() {
				snapshot = previous
				return nil
			}
		}
		result, v, err := s.probeModels(ctx, c)
		if err != nil {
			return err
		}
		state = result
		if state == "updated" {
			snapshot, err = s.ModelCache.Store(ctx, key, v)
			if err != nil {
				return err
			}
		}
		if revision != "" && state != "busy" {
			*last = models.Check{Finished: s.Now().UTC(), Revision: revision, Result: state}
		}
		return nil
	})
	return state, snapshot, err
}

func (s *Service) probeModels(ctx context.Context, c agent.Connection) (string, models.Snapshot, error) {
	var empty models.Snapshot
	if c.ReadModels == nil {
		return "unsupported", empty, nil
	}
	release, ok, err := s.Locks.TryUseProvider(ctx, c.Target.Provider)
	if err != nil {
		return "", empty, err
	}
	if !ok {
		return "busy", empty, nil
	}
	defer release()
	v := models.Snapshot{At: s.Now().UTC()}
	v.Options, err = c.ReadModels(ctx)
	switch {
	case ctx.Err() != nil:
		return "", empty, ctx.Err()
	case errors.Is(err, agent.ErrNotInstalled):
		return "not_installed", empty, nil
	case err != nil:
		return "unavailable", empty, nil
	case len(v.Options) == 0:
		return "no_data", empty, nil
	case !v.Valid():
		return "invalid", empty, nil
	}
	return "updated", v, nil
}
