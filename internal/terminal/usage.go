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
	if f.Parse(args) != nil || f.NArg() > 1 || interactive && f.NArg() != 0 || q.Model != "" && q.Period == "" || all && q.Provider != "" || !interactive && all && !q.Refresh {
		return q, machine, errors.New("usage [--since 24h|7d|30d|90d [--model NAME]] [ID] / usage --refresh [--provider NAME | --all]")
	}
	if q.Refresh || q.Provider != "" {
		if f.NArg() != 0 || q.Period != "" {
			return q, machine, errors.New("利用枠を取得するときは ID や期間を指定できません")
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
	if all || !interactive {
		q.Thread = f.Arg(0)
	}
	return q, machine, nil
}

func renderReport(w io.Writer, v meter.Report) {
	fmt.Fprintf(w, "%s  %s 〜 %s\n", field(v.Period), v.From.Local().Format(time.RFC3339), v.Until.Local().Format(time.RFC3339))
	if len(v.Rows) == 0 {
		fmt.Fprintln(w, "この期間の使用量の記録はありません")
		return
	}
	var priced bool
	for _, g := range v.Rows {
		model := g.Model
		if model == "" {
			model = "既定"
		}
		tokens := "?"
		if g.Measured > 0 {
			tokens = number(&g.Tokens)
		}
		fmt.Fprintf(w, "%s/%s  [%s]  %s tokens  計測 %d/%dターン\n", field(g.Provider), field(model), field(g.Profile[:min(len(g.Profile), 8)]), tokens, g.Measured, g.Turns)
		if g.Detailed > 0 {
			x := g.Breakdown
			fmt.Fprintf(w, "  内訳 %d件  通常入力 %d  出力 %d  キャッシュ読込 %d  書込 %d", g.Detailed, x.Input, x.Output, x.Read, x.Write)
			if g.CachePercent != nil {
				fmt.Fprintf(w, "  ヒット率 %.1f%%", *g.CachePercent)
			}
			fmt.Fprintln(w)
		}
		if g.APIUSD != nil {
			fmt.Fprintf(w, "  API 換算 $%.6f\n", *g.APIUSD)
			priced = true
		}
	}
	if priced {
		fmt.Fprintln(w, "API 換算は設定した単価による目安です。契約の請求額とは異なります。")
	}
}
