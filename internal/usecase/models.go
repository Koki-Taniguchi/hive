package usecase

import (
	"context"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

// ModelCache holds replaceable profile metadata. Store returns the winner
// when a newer refresh committed first. Never hold the lock for a CLI call.
type ModelCache interface {
	Load(models.Scope) (models.Snapshot, error)
	Store(context.Context, models.Scope, models.Snapshot) (models.Snapshot, error)
}

// Models never starts an external command for a normal picker. A failed
// refresh reports a short reason and leaves the previous choices available.
func (s *Service) Models(ctx context.Context, project, provider string, refresh bool) (models.Catalog, error) {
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
	if refresh {
		if choice.Disabled {
			state = "disabled"
		} else {
			state, snapshot, err = s.probeModels(ctx, c)
			if err != nil {
				return models.Catalog{}, err
			}
		}
	}
	if state == "updated" {
		snapshot, err = s.ModelCache.Store(ctx, key, snapshot)
	} else {
		snapshot, err = s.ModelCache.Load(key)
	}
	if err != nil {
		return models.Catalog{}, err
	}
	out := models.Build(key.Provider, snapshot, cfg.ModelNames(project, key.Provider))
	out.Refresh = state
	return out, nil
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
