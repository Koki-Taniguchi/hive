package models

import (
	"slices"
	"strings"
)

var agyLevels = []string{"low", "medium", "high", "xhigh", "max"}

// AgyVariant splits old wire IDs. Only Antigravity uses this convention.
func AgyVariant(id string) (string, string) {
	if base, level, _ := strings.CutLast(id, "-"); slices.Contains(agyLevels, level) && base != Default && ValidID(base) {
		return base, level
	}
	return id, ""
}

// agy models lists variants, whereas ACP exposes model and thought_level
// independently. Project the cached rows at read time, including older caches.
func agyFamilies(raw []Option, labels map[string]string) []Option {
	var out []Option
	index := make(map[string]int)
	for _, o := range raw {
		base, level := AgyVariant(o.ID)
		if level != "" {
			if i := strings.LastIndex(o.Label, " ("); i > 0 && strings.EqualFold(o.Label[i:], " ("+level+")") {
				o.Label = o.Label[:i]
			}
			o.ID, o.Efforts = base, []string{level}
		}
		if i, found := index[o.ID]; found {
			out[i].Efforts = slices.Concat(out[i].Efforts, o.Efforts)
			if level == "" {
				out[i].Label = o.Label
			}
			continue
		}
		index[o.ID] = len(out)
		out = append(out, o)
	}
	for i, o := range out {
		// Prefer a family label. Otherwise migrate old variant overrides in
		// a stable order, without writing to the user's settings.
		levels := []string{}
		for _, level := range agyLevels {
			if slices.Contains(o.Efforts, level) {
				levels = append(levels, level)
			}
			id := o.ID + "-" + level
			if name, ok := labels[id]; ok {
				if _, exists := labels[o.ID]; !exists {
					labels[o.ID] = name
				}
				delete(labels, id)
			}
		}
		out[i].Efforts = levels
	}
	return out
}
