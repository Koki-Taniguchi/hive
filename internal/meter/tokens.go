// Package meter normalizes per-turn counters and summarizes completed
// observations. Session counters and context occupancy are never summed.
package meter

import "math"

// Tokens are disjoint buckets. Input is the uncached part of the prompt.
// Reasoning already counted in output must not be added again.
type Tokens struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
	Read   int64 `json:"cache_read"`
	Write  int64 `json:"cache_write"`
}

func sum(values ...int64) (int64, bool) {
	var n int64
	for _, v := range values {
		if v < 0 || v > math.MaxInt64-n {
			return 0, false
		}
		n += v
	}
	return n, true
}

func (t Tokens) Total() *int64 {
	n, ok := sum(t.Input, t.Output, t.Read, t.Write)
	if !ok {
		return nil
	}
	return &n
}

// Split accepts both inclusive and exclusive prompt counters. Prefer the
// reported total. If the numbers cannot be reconciled, omit the breakdown.
func Split(input, output, total *int64, read, write int64) *Tokens {
	if input == nil || output == nil || total == nil {
		return nil
	}
	if _, ok := sum(*input, *output); !ok || *total < *output {
		return nil
	}
	cache, ok := sum(read, write)
	prompt := *total - *output
	if !ok || cache > prompt {
		return nil
	}
	if *input != prompt && *input != prompt-cache && *input != prompt-write {
		return nil
	}
	return &Tokens{Input: prompt - cache, Output: *output, Read: read, Write: write}
}

func Add(a, b *Tokens) *Tokens {
	if a == nil || b == nil {
		return nil
	}
	x, y := a.Total(), b.Total()
	if x == nil || y == nil || *y > math.MaxInt64-*x {
		return nil
	}
	return &Tokens{Input: a.Input + b.Input, Output: a.Output + b.Output, Read: a.Read + b.Read, Write: a.Write + b.Write}
}
