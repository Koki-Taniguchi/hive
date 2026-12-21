package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func modelRequest(projects Projects, args []string) (q host.Request, machine bool, err error) {
	f := commandFlags("providers --models", &machine)
	var project string
	f.StringVar(&project, "project", "", "")
	f.BoolVar(&q.Refresh, "refresh", false, "")
	f.Func("provider", "", func(name string) error {
		if q.Provider != "" || !knownProvider(name) {
			return errLaunch
		}
		q.Provider = name
		return nil
	})
	if err = f.Parse(args); err != nil {
		return
	}
	if f.NArg() != 0 {
		return host.Request{}, machine, errLaunch
	}
	q.Project, err = projects.Resolve(project)
	if err == nil {
		q.Op = host.Models
	}
	return
}

func knownProvider(name string) bool {
	switch name {
	case "codex", "claude", "agy", "pi":
		return true
	}
	return false
}

func matchesModels(provider string, v *models.Catalog) bool {
	if v == nil || !knownProvider(v.Provider) || provider != "" && provider != v.Provider {
		return false
	}
	if len(v.Options) == 0 || len(v.Options) > models.MaxCatalogOptions || v.Options[0].ID != models.Default {
		return false
	}
	seen := make(map[string]bool)
	for _, o := range v.Options {
		if !o.Valid() || seen[o.ID] {
			return false
		}
		seen[o.ID] = true
	}
	return true
}

func modelHeader(w io.Writer, v models.Catalog) {
	from := "bundled"
	if v.Source == "cache" {
		from = "cached " + v.At.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintf(w, "%s  %s\n", field(v.Provider), from)
	switch v.Refresh {
	case "", "updated":
	case "disabled":
		fmt.Fprintln(w, "Provider is disabled in settings; refresh skipped.")
	default:
		fmt.Fprintf(w, "Could not refresh models (%s); showing cached or bundled list.\n", field(v.Refresh))
	}
}

func renderModels(w io.Writer, v models.Catalog) {
	modelHeader(w, v)
	for _, o := range v.Options {
		fmt.Fprintf(w, "  %s  %s\n", field(o.ID), modelDescription(o))
	}
}

func modelDescription(o models.Option) string {
	desc := field(o.Label)
	if len(o.Efforts) > 0 {
		desc += "  ·  " + strings.Join(o.Efforts, " / ")
	}
	return desc
}

func (d dialogue) modelProject() string {
	if d.scratch {
		return ""
	}
	return d.dir
}

func loadCatalog(ctx context.Context, api host.Executor, d dialogue, provider string, refresh bool) (models.Catalog, error) {
	q := host.Request{Op: host.Models, Provider: provider, Project: d.modelProject(), Refresh: refresh}
	r, err := api.Call(ctx, q, host.Events{})
	if err != nil {
		return models.Catalog{}, err
	}
	if !matchesModels(provider, r.Models) {
		return models.Catalog{}, usecase.ErrChanged
	}
	return *r.Models, nil
}

type catalogReader func(provider string, refresh bool) (models.Catalog, error)

// Share one local read per provider across the popup, completion, and picker.
// The next command sees project changes and refreshes from other clients.
func (c Client) catalogsForLine(ctx context.Context, d dialogue) catalogReader {
	type entry struct {
		v          models.Catalog
		err        error
		generation uint64
	}
	cache := make(map[string]entry)
	api, watch := c.API, c.modelWatch
	return func(p string, refresh bool) (models.Catalog, error) {
		var generation uint64
		if watch != nil {
			generation = watch.Generation(p)
		}
		if item, ok := cache[p]; ok && !refresh && item.generation == generation {
			return item.v, item.err
		}
		v, err := loadCatalog(ctx, api, d, p, refresh)
		cache[p] = entry{v, err, generation}
		return v, err
	}
}

func (c Client) modelCatalog(provider string) models.Catalog {
	if c.catalog != nil {
		if v, err := c.catalog(provider, false); err == nil {
			return v
		}
	}
	return models.Build(provider, models.Snapshot{}, nil)
}
