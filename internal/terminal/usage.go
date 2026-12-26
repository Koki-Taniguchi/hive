package terminal

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func usageRequest(args []string, id string, interactive bool, current string) (host.Request, bool, error) {
	q := host.Request{Op: host.Usage, Thread: id}
	f := flag.NewFlagSet("usage", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var machine, all bool
	f.BoolVar(&all, "all", false, "")
	f.BoolVar(&q.Refresh, "refresh", false, "")
	f.StringVar(&q.Provider, "provider", "", "")
	if !interactive {
		f.BoolVar(&machine, "json", false, "")
	}
	f.StringVar(&q.Period, "since", "", "")
	f.StringVar(&q.Model, "model", "", "")
	f.StringVar(&q.GroupBy, "group-by", "", "")
	err := f.Parse(args)
	if errors.Is(err, flag.ErrHelp) && !interactive {
		return q, machine, err
	}
	if q.GroupBy != "" && q.Period == "" {
		q.Period = "all"
	}
	if err != nil || f.NArg() > 1 || interactive && f.NArg() != 0 || q.Model != "" && q.Period == "" || all && q.Provider != "" || !interactive && all && !q.Refresh {
		return q, machine, errors.New("usage [--since 24h|7d|30d|90d|all] [--group-by project|session] [--model NAME] [ID] / usage --refresh [--provider NAME | --all]")
	}
	if q.Refresh || q.Provider != "" {
		if f.NArg() != 0 || q.Period != "" {
			return q, machine, errors.New("cannot specify thread ID, --since or --group-by with --refresh or --provider")
		}
		q.Thread = ""
		if q.Provider == "" && !all {
			q.Provider = current
			if q.Provider == "" {
				q.Provider = "codex"
			}
		}
		return q, machine, nil
	}
	if q.Period != "" {
		if _, err := meter.Duration(q.Period); err != nil {
			return q, machine, err
		}
	}
	if err := meter.ValidateGroup(q.GroupBy); err != nil {
		return q, machine, err
	}
	if all || !interactive {
		q.Thread = f.Arg(0)
	}
	return q, machine, nil
}

// isLatestUsage reports a request for the latest usage of each profile.
func isLatestUsage(q host.Request) bool {
	return q.Op == host.Usage && q.Period == "" && !q.Refresh && q.Provider == "" && !q.CurrentProfiles
}

// totalPeriods ends with the longest one, which covers the models of the others.
var totalPeriods = [...]string{"24h", "7d", "30d"}

type modelTotal struct {
	name  string
	cells [len(totalPeriods)]meter.Group
}

func (m *modelTotal) add(period int, g meter.Group) {
	c := &m.cells[period]
	c.Turns += g.Turns
	c.Measured += g.Measured
	c.Tokens += g.Tokens
}

// showTotals adds the tokens by model to the latest usage, which stays valid
// without them.
func (c Client) showTotals(ctx context.Context, thread string) {
	rows, err := c.modelTotals(ctx, thread)
	if err != nil {
		fmt.Fprintln(c.Err, c.style().errorLine("tokens by model: "+err.Error()))
	} else if len(rows) > 0 {
		renderTotals(c.Out, rows, thread != "", c.style())
	}
}

// modelTotals merges the profiles of each model. The last row is the total.
func (c Client) modelTotals(ctx context.Context, thread string) ([]*modelTotal, error) {
	models := map[[2]string]*modelTotal{}
	total := modelTotal{name: "total"}
	last := len(totalPeriods) - 1
	for i, period := range totalPeriods {
		q := host.Request{Op: host.Usage, Thread: thread, Period: period}
		r, err := c.API.Call(ctx, q, host.Events{})
		if err != nil {
			return nil, err
		}
		if !responseMatches(q, r) {
			return nil, usecase.ErrChanged
		}
		for _, g := range r.Report.Rows {
			k := [2]string{g.Provider, g.Model}
			if models[k] == nil {
				models[k] = &modelTotal{name: field(g.Provider) + "/" + field(cmp.Or(g.Model, "default"))}
			}
			models[k].add(i, g)
			total.add(i, g)
		}
	}
	if len(models) == 0 {
		return nil, nil
	}
	rows := slices.SortedFunc(maps.Values(models), func(a, b *modelTotal) int {
		return cmp.Or(cmp.Compare(b.cells[last].Tokens, a.cells[last].Tokens), strings.Compare(a.name, b.name))
	})
	return append(rows, &total), nil
}

func renderTotals(w io.Writer, rows []*modelTotal, scoped bool, st style) {
	scope := "all conversations"
	if scoped {
		scope = "this conversation"
	}
	fmt.Fprintf(w, "%s %s\n", st.bold("Tokens by model"), st.dim("("+scope+", including cached input)"))
	var names int
	var widths [len(totalPeriods)]int
	texts := make([][len(totalPeriods)]string, len(rows))
	for i, m := range rows {
		names = max(names, utf8.RuneCountInString(m.name))
		for j, g := range m.cells {
			switch {
			case g.Measured > 0:
				texts[i][j] = tokenCount(g.Tokens)
			case g.Turns > 0:
				texts[i][j] = "?"
			default:
				texts[i][j] = "-"
			}
			widths[j] = max(widths[j], len(totalPeriods[j]), len(texts[i][j]))
		}
	}
	line := func(name string, cells [len(totalPeriods)]string) string {
		var s strings.Builder
		fmt.Fprintf(&s, "  %-*s", names, name)
		for j, text := range cells {
			fmt.Fprintf(&s, "  %*s", widths[j], text)
		}
		return s.String()
	}
	fmt.Fprintln(w, st.dim(line("", totalPeriods)))
	for i, m := range rows {
		fmt.Fprintln(w, line(m.name, texts[i]))
	}
	all := rows[len(rows)-1].cells[len(totalPeriods)-1]
	if n := all.Turns - all.Measured; n > 0 {
		fmt.Fprintf(w, "  %s\n", st.dim(fmt.Sprintf("%d turns without token counts are not included", n)))
	}
}

func renderReport(w io.Writer, v meter.Report) {
	until := v.Until.Local().Format(time.RFC3339)
	if v.Period == "all" {
		fmt.Fprintf(w, "all  until %s\n", until)
	} else {
		fmt.Fprintf(w, "%s  %s .. %s\n", field(v.Period), v.From.Local().Format(time.RFC3339), until)
	}
	if len(v.Rows) == 0 {
		fmt.Fprintln(w, "No usage records in this period")
		return
	}
	var priced bool
	indent := ""
	if v.GroupBy != "" {
		indent = "  "
	}
	for i, g := range v.Rows {
		if v.GroupBy != "" && (i == 0 || g.Project != v.Rows[i-1].Project || g.Session != v.Rows[i-1].Session) {
			renderReportGroup(w, g)
		}
		model := g.Model
		if model == "" {
			model = "default"
		}
		tokens := "?"
		if g.Measured > 0 {
			tokens = number(&g.Tokens)
		}
		fmt.Fprintf(w, "%s%s/%s  [%s]  %s tokens  measured %d/%d turns\n", indent, field(g.Provider), field(model), field(g.Profile[:min(len(g.Profile), 8)]), tokens, g.Measured, g.Turns)
		if g.Detailed > 0 {
			x := g.Breakdown
			fmt.Fprintf(w, "%s  breakdown %d  in %d  out %d  cache-read %d  cache-write %d", indent, g.Detailed, x.Input, x.Output, x.Read, x.Write)
			if g.CachePercent != nil {
				fmt.Fprintf(w, "  hit %.1f%%", *g.CachePercent)
			}
			fmt.Fprintln(w)
		} else if v.GroupBy != "" {
			fmt.Fprintf(w, "%s  in ?  out ?\n", indent)
		}
		if g.APIUSD != nil {
			fmt.Fprintf(w, "%s  est. API $%.6f\n", indent, *g.APIUSD)
			priced = true
		}
	}
	if priced {
		fmt.Fprintln(w, "Estimated API cost is based on configured prices and may differ from your plan billing.")
	}
}

func renderReportGroup(w io.Writer, g meter.Group) {
	project := g.Project
	if project == "" {
		project = "unknown project"
	}
	if g.Session == "" {
		fmt.Fprintln(w, field(project))
		return
	}
	title := ""
	if g.Title != "" {
		title = field(g.Title) + "  "
	}
	fmt.Fprintf(w, "[%s]  %s%s\n", field(g.Session), title, field(project))
}
