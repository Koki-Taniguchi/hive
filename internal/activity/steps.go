package activity

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

type StepStatus string

const (
	StepPending    StepStatus = "pending"
	StepInProgress StepStatus = "in_progress"
	StepDone       StepStatus = "done"
	StepSkipped    StepStatus = "skipped"
	StepFailed     StepStatus = "failed"
)

const (
	MaxSteps         = 12
	MaxStepTitleSize = 160
)

type Step struct {
	Title  string     `json:"title"`
	Status StepStatus `json:"status"`
}

func ValidStepStatus(s StepStatus) bool {
	switch s {
	case StepPending, StepInProgress, StepDone, StepSkipped, StepFailed:
		return true
	}
	return false
}

func normalizeStepTitle(raw string) (string, bool) {
	if !utf8.ValidString(raw) {
		return "", false
	}
	// Replace control characters (including CR/LF/TAB and ANSI ESC) so step
	// titles remain single-line and safe for terminal rendering.
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, raw)
	title := strings.Join(strings.Fields(clean), " ")
	if title == "" || utf8.RuneCountInString(title) > MaxStepTitleSize {
		return "", false
	}
	return title, true
}

func ValidateSteps(steps []Step) ([]Step, bool) {
	if len(steps) == 0 || len(steps) > MaxSteps {
		return nil, false
	}
	out := make([]Step, len(steps))
	for i, st := range steps {
		if !ValidStepStatus(st.Status) {
			return nil, false
		}
		title, ok := normalizeStepTitle(st.Title)
		if !ok {
			return nil, false
		}
		out[i] = Step{Title: title, Status: st.Status}
	}
	return out, true
}

func EncodeSteps(steps []Step) string {
	norm, ok := ValidateSteps(steps)
	if !ok {
		return ""
	}
	b, _ := json.Marshal(norm)
	return string(b)
}

func DecodeSteps(raw string) ([]Step, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var steps []Step
	if json.Unmarshal([]byte(raw), &steps) != nil {
		return nil, false
	}
	return ValidateSteps(steps)
}

func StepSummary(steps []Step) (done, total int, active string) {
	total = len(steps)
	for _, st := range steps {
		if st.Status == StepDone {
			done++
		}
		if active == "" && st.Status == StepInProgress {
			active = st.Title
		}
	}
	return done, total, active
}

// StepGap flags a plan update which silently dropped unfinished work.
// A completed, failed or explicitly skipped step retires its old title.
func StepGap(previous, next []Step) string {
	for _, old := range previous {
		if old.Status != StepPending && old.Status != StepInProgress {
			continue
		}
		if !slices.ContainsFunc(next, func(s Step) bool { return s.Title == old.Title }) {
			return "Unfinished steps disappeared. Check for missed work or intentional plan changes."
		}
	}
	return ""
}
