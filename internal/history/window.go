package history

import (
	"encoding/json"
	"strconv"
)

// selectWindow receives a nonempty history and its initial encoded envelope.
// Keep the first request, then the longest recent suffix, then the complete
// opening exchange if it still fits. Serialize the chosen suffix only once
// on the common path where the full opening fits.
func selectWindow(turns []Exchange, selection Snapshot, data []byte, budget int) plan {
	first := &turns[0]
	selection.Opening = openingCandidate(first.User, budget-len(data))
	if selection.Opening != "" {
		if opening := selection.encode(); len(opening) <= budget {
			data = opening
		} else {
			selection.Opening = ""
		}
	}
	start := recentStart(turns, budget-len(data))
	selection.Recent = turns[start:]
	selection.Omitted = start
	if first.mayFit(budget) {
		full := selection
		full.Opening = ""
		full.First = first
		full.Omitted--
		if raw := full.encode(); len(raw) <= budget {
			return plan{Context: string(raw), Omitted: full.Omitted, missingLatest: len(turns) > 1 && start == len(turns)}
		}
	}
	if start < len(turns) {
		data = selection.encode()
	}
	return plan{Context: string(data), Omitted: start, missingLatest: start == len(turns)}
}

// These lower bounds skip expensive encodes of oversized turns. Escaping
// and optional fields can increase the size, so still verify the final JSON.
func openingCandidate(text string, free int) string {
	if len(text)+len(`,"first_request_only":""`) > free {
		return ""
	}
	return text
}

func (x *Exchange) mayFit(budget int) bool {
	return len(`{"user":"","outcome":""}`)+len(x.Outcome)+x.textBytes() <= budget
}

func (x Exchange) textBytes() int {
	total := len(x.User) + len(x.Assistant)
	for _, additional := range x.Steers {
		total += len(additional.Text) + len(additional.Delivery)
	}
	for _, file := range x.Files {
		total += len(file.Path) + len(file.Comment)
	}
	return total
}

func decimalSize(n int) int {
	var digits [20]byte
	return len(strconv.AppendInt(digits[:0], int64(n), 10))
}

// recentStart walks a non-empty history once, leaving the opening separate.
// Each extra turn costs its own JSON size plus a comma. Replace the digits
// of the original omission count with those of each candidate before testing
// it. Removing a digit can never outweigh the cost of an added exchange.
func recentStart(turns []Exchange, free int) int {
	remaining := free + decimalSize(len(turns)) - len(`,"recent":[]`)
	for i := len(turns) - 1; i > 0; i-- {
		limit := remaining - decimalSize(i)
		if !turns[i].mayFit(limit) {
			return i + 1
		}
		raw, _ := json.Marshal(&turns[i])
		if len(raw) > limit {
			return i + 1
		}
		remaining -= len(raw) + 1
	}
	return 1
}
