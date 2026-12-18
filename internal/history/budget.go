package history

// historyRoom charges the current input and framing once. The caller may
// reserve more for files before applying the independent history ceiling.
func historyRoom(promptBytes, window int) int {
	if window <= 0 {
		window = DefaultWindow
	}
	return Available(window) - promptBytes - 256
}

func historyLimit(room, limit int) int {
	if limit == 0 {
		limit = DefaultCap
	}
	return min(limit, MaxBytes, room)
}

func budgetFor(prompt string, window, limit int) int {
	return historyLimit(historyRoom(len(prompt), window), limit)
}
