// Package schedule implements pure cron parsing, interval/one-shot scheduling,
// target planning, and silent-settle outcome evaluation for scheduled tasks (CFG-09).
package schedule

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidCron = errors.New("invalid cron expression")
)

type field struct {
	bits uint64
	wild bool
}

func (f field) has(v int) bool {
	if v < 0 || v >= 64 {
		return false
	}
	return f.bits&(uint64(1)<<uint(v)) != 0
}

// CronExpr is a parsed 5-field standard cron schedule (minute hour dom month dow).
type CronExpr struct {
	raw    string
	minute field
	hour   field
	dom    field
	month  field
	dow    field
}

func (c CronExpr) String() string { return c.raw }

// ParseCron parses a 5-field cron expression or a standard macro
// (@hourly, @daily, @midnight, @weekly, @monthly, @yearly, @annually).
func ParseCron(expr string) (CronExpr, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return CronExpr{}, fmt.Errorf("%w: empty expression", ErrInvalidCron)
	}
	expanded := expandMacro(trimmed)
	parts := strings.Fields(expanded)
	if len(parts) != 5 {
		return CronExpr{}, fmt.Errorf("%w: expected 5 fields, got %d", ErrInvalidCron, len(parts))
	}
	minute, err := parseField(parts[0], 0, 59, false)
	if err != nil {
		return CronExpr{}, fmt.Errorf("%w: minute: %v", ErrInvalidCron, err)
	}
	hour, err := parseField(parts[1], 0, 23, false)
	if err != nil {
		return CronExpr{}, fmt.Errorf("%w: hour: %v", ErrInvalidCron, err)
	}
	dom, err := parseField(parts[2], 1, 31, false)
	if err != nil {
		return CronExpr{}, fmt.Errorf("%w: day-of-month: %v", ErrInvalidCron, err)
	}
	month, err := parseField(parts[3], 1, 12, false)
	if err != nil {
		return CronExpr{}, fmt.Errorf("%w: month: %v", ErrInvalidCron, err)
	}
	dow, err := parseField(parts[4], 0, 6, true)
	if err != nil {
		return CronExpr{}, fmt.Errorf("%w: day-of-week: %v", ErrInvalidCron, err)
	}
	return CronExpr{
		raw:    trimmed,
		minute: minute,
		hour:   hour,
		dom:    dom,
		month:  month,
		dow:    dow,
	}, nil
}

func expandMacro(expr string) string {
	switch strings.ToLower(expr) {
	case "@yearly", "@annually":
		return "0 0 1 1 *"
	case "@monthly":
		return "0 0 1 * *"
	case "@weekly":
		return "0 0 * * 0"
	case "@daily", "@midnight":
		return "0 0 * * *"
	case "@hourly":
		return "0 * * * *"
	default:
		return expr
	}
}

func parseField(spec string, minVal, maxVal int, wrapSeven bool) (field, error) {
	if spec == "*" {
		return field{bits: rangeBits(minVal, maxVal, 1), wild: true}, nil
	}
	var bits uint64
	for part := range strings.SplitSeq(spec, ",") {
		if part == "" {
			return field{}, errors.New("empty list item")
		}
		base, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return field{}, fmt.Errorf("invalid step %q", stepStr)
			}
			step = n
		}
		var lo, hi int
		switch {
		case base == "*":
			lo, hi = minVal, maxVal
		case strings.Contains(base, "-"):
			aStr, bStr, ok := strings.Cut(base, "-")
			if !ok || strings.Contains(bStr, "-") {
				return field{}, fmt.Errorf("invalid range %q", base)
			}
			a, err := parseAtom(aStr, minVal, maxVal, wrapSeven)
			if err != nil {
				return field{}, err
			}
			b, err := parseAtom(bStr, minVal, maxVal, wrapSeven)
			if err != nil {
				return field{}, err
			}
			if a > b {
				return field{}, fmt.Errorf("range start %d > end %d", a, b)
			}
			lo, hi = a, b
		default:
			v, err := parseAtom(base, minVal, maxVal, wrapSeven)
			if err != nil {
				return field{}, err
			}
			lo = v
			if hasStep {
				hi = maxVal
			} else {
				hi = v
			}
		}
		bits |= rangeBits(lo, hi, step)
	}
	return field{bits: bits, wild: false}, nil
}

func parseAtom(s string, minVal, maxVal int, wrapSeven bool) (int, error) {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	if wrapSeven && v == 7 {
		v = 0
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range [%d,%d]", v, minVal, maxVal)
	}
	return v, nil
}

func rangeBits(lo, hi, step int) uint64 {
	var bits uint64
	for v := lo; v <= hi; v += step {
		bits |= uint64(1) << uint(v)
	}
	return bits
}

// MatchesDay checks standard Vixie cron day-of-month / day-of-week matching.
func (c CronExpr) matchesDay(t time.Time) bool {
	domMatch := c.dom.has(t.Day())
	dowMatch := c.dow.has(int(t.Weekday()))
	if c.dom.wild && c.dow.wild {
		return true
	}
	if c.dom.wild {
		return dowMatch
	}
	if c.dow.wild {
		return domMatch
	}
	return domMatch || dowMatch
}

// Next returns the earliest time strictly after `after` (at minute granularity)
// that matches this cron expression. Returns (zero, false) if no match exists
// within 5 years (for example, February 31).
func (c CronExpr) Next(after time.Time) (time.Time, bool) {
	t := after.Truncate(time.Minute).Add(time.Minute)
	limitYear := t.Year() + 5
	for t.Year() <= limitYear {
		if !c.month.has(int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.matchesDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.hour.has(t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if !c.minute.has(t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}
