package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/host"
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

func (c Client) chooseModel(ctx context.Context, d *dialogue, arg string, in lineReader) error {
	p, m := modelTarget(d.provider, arg)
	if arg == "" || arg == "--refresh" {
		project := d.dir
		if d.scratch {
			project = ""
		}
		q := host.Request{Op: host.Models, Provider: d.provider, Project: project, Refresh: arg == "--refresh"}
		r, err := c.API.Call(ctx, q, host.Events{})
		if err == nil && !matchesModels(q.Provider, r.Models) {
			err = usecase.ErrChanged
		}
		if err != nil {
			fmt.Fprintln(c.Err, "hive:", Safe(err.Error()))
			return ctx.Err()
		}
		p, m, err = c.pickModel(ctx, *r.Models, d.model, in)
		if err != nil || p == "" {
			return err
		}
	}
	if !models.ValidID(m) {
		fmt.Fprintln(c.Err, "/model [provider/model | model | --refresh]")
		return nil
	}
	if d.access.plan && !c.supportsPlan(p) {
		fmt.Fprintln(c.Err, usecase.ErrPlanUnavailable)
		return nil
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
	d.provider, d.model = p, m
	return nil
}

func (c Client) pickModel(ctx context.Context, v models.Catalog, active string, in lineReader) (string, string, error) {
	if active == "" {
		active = models.Default
	}
	providers := [...]string{"codex", "claude", "agy", "pi"}
	providerNames := [...]string{"Codex", "Claude Code", "Antigravity", "Pi"}
	items := make([]pickerItem, 0, len(providers)+len(v.Options))
	for i, p := range providers {
		label := fmt.Sprintf("Switch CLI  %s (%s)", providerNames[i], p)
		items = append(items, pickerItem{label: label, search: strings.ToLower(p + " " + providerNames[i]), active: p == v.Provider && active == models.Default})
	}
	for _, o := range v.Options {
		label := fmt.Sprintf("%s  %s", field(o.ID), field(o.Label))
		items = append(items, pickerItem{label: label, search: strings.ToLower(v.Provider + " " + o.ID + " " + o.Label), active: o.ID == active})
	}
	if idx, handled, err := c.pickInteractive(ctx, in, fmt.Sprintf("Select model (%s / %s)", field(v.Provider), field(active)), items); handled {
		if err != nil || idx < 0 {
			return "", "", err
		}
		if idx < len(providers) {
			return providers[idx], models.Default, nil
		}
		return v.Provider, v.Options[idx-len(providers)].ID, nil
	}
	fmt.Fprintf(c.Out, "Current  %s  %s\n1  Codex    2  Claude Code    3  Antigravity    4  Pi\n", field(v.Provider), field(active))
	modelHeader(c.Out, v)
	const page = 10
	start := 0
	for {
		end := min(start+page, len(v.Options))
		for i := start; i < end; i++ {
			o := v.Options[i]
			fmt.Fprintf(c.Out, "%2d  %s  %s\n", len(providers)+1+i, field(o.ID), field(o.Label))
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
