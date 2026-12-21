package lineinput

import "unicode"

// TerminalWidth respects narrow splits. Only a missing or failed measurement
// uses the conventional 80-column fallback.
func TerminalWidth(measure func() int) int {
	if measure != nil {
		if w := measure(); w > 0 {
			return w
		}
	}
	return 80
}

// RuneWidth returns the approximate terminal cell width of r (0, 1, or 2)
// without third-party dependencies.
func RuneWidth(r rune) int {
	if r > 0 && r < 0x80 {
		return 1
	}
	if r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

func isWideRune(r rune) bool {
	return (r >= 0x1100 && r <= 0x115F) ||
		r == 0x2329 || r == 0x232A ||
		(r >= 0x2E80 && r <= 0x303E) ||
		(r >= 0x3040 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x20000 && r <= 0x3FFFD)
}

// VisibleWidth measures the display column width of s, ignoring ANSI CSI SGR
// sequences (\033[...m).
func VisibleWidth(s string) int {
	w := 0
	inEsc := false
	for _, r := range s {
		if inEsc {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEsc = false
			}
			continue
		}
		if r == '\x1b' {
			inEsc = true
			continue
		}
		w += RuneWidth(r)
	}
	return w
}
