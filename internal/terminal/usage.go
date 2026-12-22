package terminal

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/meter"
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
