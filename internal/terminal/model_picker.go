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
		fmt.Fprintln(c.Err, "/model [CLI/モデル名 | モデル名 | --refresh]")
		return nil
	}
	if d.access.plan && !c.supportsPlan(p) {
		fmt.Fprintln(c.Err, usecase.ErrPlanUnavailable)
		return nil
	}
	if p != d.provider && !d.access.plan {
		d.access = permissionChoice{next: policy.Default}
	}
	d.provider, d.model = p, m
	return nil
}

func (c Client) pickModel(ctx context.Context, v models.Catalog, active string, in lineReader) (string, string, error) {
	if active == "" {
		active = models.Default
	}
	fmt.Fprintf(c.Out, "使用中  %s  %s\n1  Codex    2  Claude Code    3  Antigravity    4  Pi\n", field(v.Provider), field(active))
	modelHeader(c.Out, v)
	const page = 10
	start := 0
	providers := [...]string{"codex", "claude", "agy", "pi"}
	for {
		end := min(start+page, len(v.Options))
		for i := start; i < end; i++ {
			o := v.Options[i]
			fmt.Fprintf(c.Out, "%2d  %s  %s\n", len(providers)+1+i, field(o.ID), field(o.Label))
		}
		if len(v.Options) > page {
			fmt.Fprint(c.Out, "n 次へ / p 前へ  ")
		}
		fmt.Fprint(c.Out, "番号またはモデル名（空欄で取消） › ")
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
			fmt.Fprintln(c.Err, "一覧の番号かモデル名を入力してください")
			continue
		}
		if n <= len(providers) {
			return providers[n-1], models.Default, nil
		}
		return v.Provider, v.Options[n-len(providers)-1].ID, nil
	}
}
