package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

// Filter before drawing the picker. Pinned order must not affect --continue.
// A specific ID takes precedence over a (possibly duplicated) display title.
func choices(rows []domain.Thread, l launch) []domain.Thread {
	var out []domain.Thread
	for _, t := range rows {
		if l.last && t.DelegatedBy != "" {
			continue
		}
		if t.Layout.Section == catalog.Archived || !l.all && t.Project != l.dir && t.Dir() != l.dir {
			continue
		}
		if l.selector != "" && t.ID == l.selector {
			return []domain.Thread{t}
		}
		if l.selector == "" || t.Title == l.selector {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b domain.Thread) int {
		if n := b.Updated.Compare(a.Updated); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (c Client) selectThread(ctx context.Context, l launch, in lineReader) (domain.Thread, error) {
	if err := ctx.Err(); err != nil {
		return domain.Thread{}, err
	}
	v, err := c.API.Call(ctx, host.Request{Op: host.List, Query: catalog.Query{State: "all"}}, host.Events{})
	if err != nil {
		return domain.Thread{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Thread{}, err
	}
	rows := choices(v.Threads, l)
	if len(rows) == 0 && l.selector != "" {
		return domain.Thread{}, fmt.Errorf("no conversations to resume match %q (use resume --all to include other projects)", l.selector)
	}
	if len(rows) == 0 {
		return domain.Thread{}, errors.New("no conversations to resume (use resume --all to include other projects)")
	}
	if l.last || l.selector != "" && len(rows) == 1 {
		return rows[0], nil
	}
	if !c.Interactive || l.print {
		return domain.Thread{}, errors.New("specify a conversation ID to resume")
	}
	return c.pickThread(ctx, rows, in)
}

// pickThread uses a fixed list. Navigation never reorders or refetches it.
func (c Client) pickThread(ctx context.Context, rows []domain.Thread, in lineReader) (domain.Thread, error) {
	items := make([]pickerItem, len(rows))
	for i, t := range rows {
		state := ""
		if t.Plan {
			state = " plan"
		}
		if t.Active != "" {
			state += " running"
		}
		label := fmt.Sprintf("%s  %s%s  %s  [%s]  %s", t.Updated.Local().Format("01-02 15:04"), target(t.Target), state, field(t.Title), field(t.ID), field(t.Dir()))
		items[i] = pickerItem{label: label, search: strings.ToLower(label)}
	}
	if idx, handled, err := c.pickInteractive(ctx, in, "Resume conversation", items); handled {
		if err != nil || idx < 0 {
			return domain.Thread{}, err
		}
		return rows[idx], nil
	}
	const page = 12
	start := 0
	for {
		end := min(start+page, len(rows))
		for i := start; i < end; i++ {
			fmt.Fprintf(c.Out, "%2d  %s\n", i+1, items[i].label)
		}
		fmt.Fprint(c.Out, "Number or ID to resume  n next / p prev / blank to cancel › ")
		answer, err := in.ReadLine(ctx)
		if errors.Is(err, io.EOF) {
			return domain.Thread{}, nil
		}
		if err != nil {
			return domain.Thread{}, err
		}
		if err := ctx.Err(); err != nil {
			return domain.Thread{}, err
		}
		answer = strings.TrimSpace(answer)
		switch answer {
		case "", "q":
			return domain.Thread{}, nil
		case "n":
			if end < len(rows) {
				start = end
			}
			continue
		case "p":
			start = max(0, start-page)
			continue
		}
		if i, e := strconv.Atoi(answer); e == nil && i >= 1 && i <= len(rows) {
			return rows[i-1], nil
		}
		for _, t := range rows {
			if t.ID == answer {
				return t, nil
			}
		}
		fmt.Fprintln(c.Err, "Enter a valid number or thread ID")
	}
}
