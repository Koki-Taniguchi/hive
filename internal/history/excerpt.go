package history

import (
	"encoding/json"
	"sort"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

// An excerpt never joins non-contiguous text into a synthetic message.
type Fragment struct {
	Start   string `json:"start,omitempty"`
	End     string `json:"end,omitempty"`
	Missing int    `json:"omitted_bytes,omitempty"`
}

type Excerpt struct {
	Activity      *activity.Summary `json:"latest_activity,omitempty"`
	Opening       *Fragment         `json:"initial_request,omitempty"`
	Imported      bool              `json:"latest_imported,omitempty"`
	Outcome       string            `json:"latest_status"`
	User          Fragment          `json:"latest_user"`
	Assistant     Fragment          `json:"latest_assistant"`
	SteersOmitted int               `json:"older_steers_omitted,omitempty"`
	Delivery      string            `json:"last_steer_delivery,omitempty"`
	Steer         *Fragment         `json:"last_steer,omitempty"`
}

type Handoff struct {
	missingLatest bool
	Context       string
	Omitted       int
	Excerpt       bool
	DeferredNotes int
	// Unsummarized counts the omitted turns after the compaction boundary.
	Unsummarized int
}

// ForTurn falls back to excerpts only if even the most recent exchange
// would be absent. The full transcript in the repository is unchanged.
func ForTurn(prompt string, turns []Exchange, notes, global map[string]string, window, limit int) (Handoff, error) {
	return turnWithin(turns, notes, global, budgetFor(prompt, window, limit))
}

func turnWithin(turns []Exchange, notes, global map[string]string, budget int) (Handoff, error) {
	base := Snapshot{Memory: notes, Global: global}
	p, err := whole(turns, base, budget)
	if err != nil {
		return Handoff{}, err
	}
	return p.render(turns, base, budget), nil
}

func (p plan) render(turns []Exchange, base Snapshot, budget int) Handoff {
	if p.missingLatest {
		if text := excerpt(turns, base, budget); text != "" {
			return Handoff{Context: text, Omitted: len(turns), Unsummarized: len(turns), Excerpt: true}
		}
	}
	return Handoff{Context: p.Context, Omitted: p.Omitted, Unsummarized: p.Omitted, missingLatest: p.missingLatest}
}

// Each part gets a share of the available encoded bytes. Short fields
// donate their unused share to later fields, especially the last reply.
func excerpt(turns []Exchange, v Snapshot, budget int) string {
	last := turns[len(turns)-1]
	x := Excerpt{Activity: last.Activity, Imported: last.Imported, Outcome: last.Outcome}
	type part struct {
		dst    *Fragment
		text   string
		weight int
	}
	var parts []part
	add := func(dst *Fragment, text string, weight int) {
		if text != "" {
			dst.Missing = len(text)
			parts = append(parts, part{dst, text, weight})
		}
	}
	if len(turns) > 1 && turns[0].User != "" {
		x.Opening = &Fragment{}
		add(x.Opening, turns[0].User, 1)
	}
	add(&x.User, last.User, 2)
	if n := len(last.Steers); n != 0 {
		end := last.Steers[n-1]
		x.Steer = &Fragment{}
		x.SteersOmitted, x.Delivery = n-1, end.Delivery
		add(x.Steer, end.Text, 1)
	}
	add(&x.Assistant, last.Assistant, 4)
	v.Omitted, v.Excerpt = len(turns), &x
	data, _ := json.Marshal(v)
	free := budget - len(data)
	// Don't evict a complete opening for a nearly empty excerpt.
	if free < 256 {
		return ""
	}
	weight := 0
	for _, p := range parts {
		weight += p.weight
	}
	for _, p := range parts {
		before := encoded(*p.dst)
		*p.dst = fit(p.text, before+free*p.weight/weight)
		free -= encoded(*p.dst) - before
		weight -= p.weight
	}
	data, _ = json.Marshal(v)
	return string(data)
}

func encoded(v Fragment) int { b, _ := json.Marshal(v); return len(b) }

// fit is called only for nonempty text with space for the omission count.
// Encode real slices, so escaping, multibyte text and HTML characters are
// all charged exactly as they are in the outer JSON message.
func fit(s string, limit int) Fragment {
	if len(s) <= limit {
		full := Fragment{Start: s}
		if encoded(full) <= limit {
			return full
		}
	}
	split := func(bytes int) Fragment {
		start, end := bytes/2, len(s)-(bytes+1)/2
		for start > 0 && !utf8.RuneStart(s[start]) {
			start--
		}
		for end < len(s) && !utf8.RuneStart(s[end]) {
			end++
		}
		return Fragment{Start: s[:start], End: s[end:], Missing: end - start}
	}
	n := sort.Search(min(len(s), limit+1), func(n int) bool { return encoded(split(n)) > limit })
	return split(n - 1)
}
