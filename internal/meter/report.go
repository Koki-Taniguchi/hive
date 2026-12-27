package meter

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
)

var ErrPeriod = errors.New("--since must be 24h, 7d, 30d, 90d or all")
var ErrGroup = errors.New("--group-by must be project or session")
var ErrPrices = errors.New("invalid pricing.json, expected provider/model keys and non-negative USD rates per million tokens")
var ErrOverflow = errors.New("token count exceeds report capacity")

// Duration returns zero for "all", which has no lower bound.
func Duration(period string) (time.Duration, error) {
	switch period {
	case "24h":
		return 24 * time.Hour, nil
	case "7d":
		return 7 * 24 * time.Hour, nil
	case "30d":
		return 30 * 24 * time.Hour, nil
	case "90d":
		return 90 * 24 * time.Hour, nil
	case "all":
		return 0, nil
	}
	return 0, ErrPeriod
}

// ValidateGroup accepts an empty grouping for the plain model report.
func ValidateGroup(by string) error {
	switch by {
	case "", "project", "session":
		return nil
	}
	return ErrGroup
}

// Prices are user-provided comparisons, not invoices. A missing rate is
// different from an explicit zero. Aliases cannot cross providers or chain.
type Price struct {
	Input  *float64 `json:"input"`
	Output *float64 `json:"output"`
	Read   *float64 `json:"cache_read"`
	Write  *float64 `json:"cache_write"`
}
type Prices struct {
	Models  map[string]Price  `json:"models"`
	Aliases map[string]string `json:"aliases"`
}

func validKey(key string) bool {
	agent, model, _ := strings.Cut(key, "/")
	return len(key) <= 1024 && agent != "" && model != "" && strings.IndexFunc(key, unicode.IsControl) < 0
}

func (p Prices) Validate() error {
	for name, price := range p.Models {
		if !validKey(name) || price == (Price{}) {
			return ErrPrices
		}
		for _, r := range []*float64{price.Input, price.Output, price.Read, price.Write} {
			if r != nil && (*r < 0 || math.IsNaN(*r) || *r > math.MaxFloat64) {
				return ErrPrices
			}
		}
	}
	for from, to := range p.Aliases {
		a, _, _ := strings.Cut(from, "/")
		b, _, _ := strings.Cut(to, "/")
		_, overlap := p.Models[from]
		if !validKey(from) || !validKey(to) || a != b || overlap || p.Aliases[to] != "" {
			return ErrPrices
		}
	}
	return nil
}

func (p Price) estimate(t Tokens) *float64 {
	var total float64
	for i, n := range []int64{t.Input, t.Output, t.Read, t.Write} {
		if n == 0 {
			continue
		}
		rate := []*float64{p.Input, p.Output, p.Read, p.Write}[i]
		if rate == nil {
			return nil
		}
		total += float64(n) / 1e6 * *rate
	}
	if total > math.MaxFloat64 {
		return nil
	}
	return &total
}

// Record carries Project, Session and Title only when the report is grouped
// by them. Records that leave them empty are merged across conversations.
type Record struct {
	Project, Session, Title  string
	Provider, Model, Profile string
	Ended                    time.Time
	Tokens                   *int64
	Breakdown                *Tokens
}
type Group struct {
	Project      string   `json:"project,omitempty"`
	Session      string   `json:"session,omitempty"`
	Title        string   `json:"title,omitempty"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model,omitempty"`
	Profile      string   `json:"profile"`
	Turns        int      `json:"turns"`
	Measured     int      `json:"measured"`
	Tokens       int64    `json:"measured_tokens"`
	Detailed     int      `json:"detailed"`
	Breakdown    Tokens   `json:"breakdown"`
	CachePercent *float64 `json:"cache_read_percent,omitempty"`
	APIUSD       *float64 `json:"estimated_api_usd,omitempty"`
}

type Report struct {
	Period  string    `json:"period"`
	GroupBy string    `json:"group_by,omitempty"`
	From    time.Time `json:"from,omitzero"`
	Until   time.Time `json:"until"`
	Rows    []Group   `json:"rows"`
}

func (g *Group) add(r Record) error {
	g.Turns++
	if r.Tokens == nil || *r.Tokens < 0 {
		return nil
	}
	total, ok := sum(g.Tokens, *r.Tokens)
	if !ok {
		return ErrOverflow
	}
	g.Measured++
	g.Tokens = total
	if r.Breakdown != nil {
		if item := r.Breakdown.Total(); item != nil && *item == *r.Tokens {
			g.Detailed++
			// Components cannot overflow if the sum of their totals fits.
			g.Breakdown = *Add(&g.Breakdown, r.Breakdown)
		}
	}
	return nil
}

func Summarize(now time.Time, period, model string, prices Prices, records []Record) (Report, error) {
	d, err := Duration(period)
	if err != nil {
		return Report{}, err
	}
	if err = prices.Validate(); err != nil {
		return Report{}, err
	}
	out := Report{Period: period, Until: now.UTC(), Rows: []Group{}}
	if d != 0 {
		out.From = now.Add(-d).UTC()
	}
	type identity struct{ project, session, provider, model, profile string }
	groups := map[identity]*Group{}
	for _, r := range records {
		if r.Ended.Before(out.From) || r.Ended.After(now) {
			continue
		}
		name := r.Model
		if alias := prices.Aliases[r.Provider+"/"+r.Model]; alias != "" {
			_, name, _ = strings.Cut(alias, "/")
		}
		if model != "" && model != name && model != r.Model {
			continue
		}
		k := identity{r.Project, r.Session, r.Provider, name, r.Profile}
		g := groups[k]
		if g == nil {
			g = &Group{Project: r.Project, Session: r.Session, Title: r.Title, Provider: r.Provider, Model: name, Profile: r.Profile}
			groups[k] = g
		}
		if err = g.add(r); err != nil {
			return Report{}, err
		}
	}
	for _, g := range groups {
		v := g.Breakdown
		if input := v.Input + v.Read + v.Write; input > 0 {
			x := 100 * float64(v.Read) / float64(input)
			g.CachePercent = &x
		}
		if p, ok := prices.Models[g.Provider+"/"+g.Model]; ok && g.Turns == g.Detailed {
			g.APIUSD = p.estimate(v)
		}
		out.Rows = append(out.Rows, *g)
	}
	slices.SortFunc(out.Rows, func(a, b Group) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Session, b.Session), strings.Compare(a.Provider, b.Provider), strings.Compare(a.Model, b.Model), strings.Compare(a.Profile, b.Profile))
	})
	return out, nil
}
