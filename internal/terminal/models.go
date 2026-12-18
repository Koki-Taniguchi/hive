package terminal

import (
	"fmt"
	"io"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/models"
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
	if len(v.Options) == 0 || v.Options[0].ID != models.Default {
		return false
	}
	seen := make(map[string]bool)
	for _, o := range v.Options {
		if !models.ValidID(o.ID) || seen[o.ID] {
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
		fmt.Fprintf(w, "  %s  %s\n", field(o.ID), field(o.Label))
	}
}
