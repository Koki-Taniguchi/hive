package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only a known CLI name can displace the current provider. In particular,
// a Pi model may itself contain one or more '/' separators.
func modelTarget(current, arg string) (string, string) {
	p, m, qualified := strings.Cut(arg, "/")
	if !knownProvider(p) {
		return current, arg
	}
	if !qualified {
		m = models.Default
	}
	return p, m
}

var modelProviders = []string{"codex", "claude", "agy", "pi"}

const modelUsage = "/model [provider/model | model | --refresh [provider]]"

func (c Client) chooseModel(ctx context.Context, d *dialogue, arg string, in lineReader) (bool, error) {
	p, m := modelTarget(d.provider, arg)
	if flag, name := split(arg); arg == "" || flag == "--refresh" {
		if name == "" {
			name = d.provider
		}
		if !knownProvider(name) {
			fmt.Fprintln(c.Err, modelUsage)
			return false, nil
		}
		if c.catalog == nil {
			c.catalog = catalogsForLine(ctx, c.API, *d)
		}
		if flag == "--refresh" && c.Raw != nil {
			fmt.Fprintf(c.Out, "Refreshing %s models…\n", name)
		}
		v, err := c.catalog(name, flag == "--refresh")
		if err != nil {
			fmt.Fprintln(c.Err, "hive:", Safe(err.Error()))
			return false, ctx.Err()
		}
		active := d.model
		if name != d.provider {
			active = ""
		} else if active == "" {
			active = models.Default
		}
		p, m, err = c.pickModel(ctx, v, active, in)
		if err != nil || p == "" {
			return false, err
		}
	}
	if !models.ValidID(m) {
		fmt.Fprintln(c.Err, modelUsage)
		return false, nil
	}
	if d.access.plan && !c.supportsPlan(p) {
		fmt.Fprintln(c.Err, usecase.ErrPlanUnavailable)
		return false, nil
	}
	if p != d.provider && !d.access.plan {
		if d.access.dangerous {
			d.access = permissionChoice{dangerous: true, next: policy.Bypass}
		} else if d.access.auto && policy.Auto.Validate(p) == nil {
			d.access = permissionChoice{auto: true, next: policy.Auto}
		} else {
			d.access = permissionChoice{next: policy.Default}
		}
	}
	d.provider = p
	var legacy policy.Effort
	d.model, legacy = domain.ModelEffort(p, m, "")
	if legacy != "" {
		d.effort, d.effortOverride = legacy, legacy
	} else if d.effort != "" && !c.supportsEffort(p, d.model, d.effort) {
		fmt.Fprintf(c.Err, "Effort %s unavailable for %s. Using provider default.\n", d.effort, field(p+"/"+m))
		d.effort, d.effortOverride = "", ""
	}
	return true, nil
}

func (c Client) pickModel(ctx context.Context, v models.Catalog, active string, in lineReader) (string, string, error) {
	if active == "" && v.Refresh == "" {
		active = models.Default
	}
	providers := modelProviders
	providerNames := [...]string{"Codex", "Claude Code", "Antigravity", "Pi"}
	type target struct{ provider, model string }
	var targets []target
	items := make([]pickerItem, 0, len(providers)+len(v.Options))
	for i, p := range providers {
		if v.Refresh != "" && p != v.Provider {
			continue
		}
		label := fmt.Sprintf("Switch CLI  %s (%s)", providerNames[i], p)
		items = append(items, pickerItem{label: label, search: strings.ToLower(p + " " + providerNames[i]), active: p == v.Provider && active == models.Default})
		targets = append(targets, target{p, models.Default})
	}
	appendModels := func(catalog models.Catalog) {
		for _, o := range catalog.Options {
			if o.ID == models.Default {
				continue
			}
			id := catalog.Provider + "/" + o.ID
			label := field(id) + "  " + modelDescription(o)
			items = append(items, pickerItem{label: label, search: strings.ToLower(id + " " + o.Label), active: catalog.Provider == v.Provider && o.ID == active})
			targets = append(targets, target{catalog.Provider, o.ID})
		}
	}
	if c.Raw != nil {
		appendModels(v)
		if v.Refresh == "" {
			for _, p := range providers {
				if p != v.Provider {
					appendModels(c.modelCatalog(p))
				}
			}
		} else {
			modelHeader(c.Out, v)
		}
	}
	title := field(v.Provider)
	if active != "" {
		title += " / " + field(active)
	}
	if idx, handled, err := c.pickInteractive(ctx, in, "Select model ("+title+")", items); handled {
		if err != nil || idx < 0 {
			return "", "", err
		}
		sel := targets[idx]
		return sel.provider, sel.model, nil
	}
	if active != "" {
		fmt.Fprintf(c.Out, "Current  %s  %s\n", field(v.Provider), field(active))
	}
	fmt.Fprintln(c.Out, "1  Codex    2  Claude Code    3  Antigravity    4  Pi")
	modelHeader(c.Out, v)
	const page = 10
	start := 0
	for {
		end := min(start+page, len(v.Options))
		for i := start; i < end; i++ {
			o := v.Options[i]
			fmt.Fprintf(c.Out, "%2d  %s  %s\n", len(providers)+1+i, field(o.ID), modelDescription(o))
		}
		if len(v.Options) > page {
			fmt.Fprint(c.Out, "n next / p prev  ")
		}
		fmt.Fprint(c.Out, "Number or model ID (blank to cancel) › ")
		answer, err := in.ReadLine(ctx)
		if errors.Is(err, io.EOF) {
			return "", "", nil
		}
		if err != nil {
			return "", "", err
		}
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		answer = strings.TrimSpace(answer)
		switch answer {
		case "", "q", "\x1b":
			return "", "", nil
		case "n":
			if end < len(v.Options) {
				start = end
			}
			continue
		case "p":
			start = max(0, start-page)
			continue
		}
		if strings.Trim(answer, "0123456789") != "" {
			p, m := modelTarget(v.Provider, answer)
			return p, m, nil
		}
		n, err := strconv.Atoi(answer)
		if err != nil || n < 1 || n > len(providers)+len(v.Options) {
			fmt.Fprintln(c.Err, "Enter a valid number or model ID")
			continue
		}
		if n <= len(providers) {
			return providers[n-1], models.Default, nil
		}
		return v.Provider, v.Options[n-len(providers)-1].ID, nil
	}
}
