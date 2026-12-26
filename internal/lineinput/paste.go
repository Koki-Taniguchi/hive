package lineinput

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	pastePlaceholderMinLines = 4
	pastePlaceholderMinBytes = 400
)

type pasteBlock struct {
	token   string
	content string
}

// isLargePaste reports whether a bracketed paste should collapse into a compact
// inline placeholder inside the composer (like Codex chat_composer.rs).
func isLargePaste(text string) bool {
	return len(text) >= pastePlaceholderMinBytes || strings.Count(text, "\n")+1 >= pastePlaceholderMinLines
}

func (s *editState) commitPaste(isFile func(path string) bool) {
	content := string(s.pasteBuf)
	s.pasteBuf = nil
	if content == "" {
		return
	}
	if images := pastedImages(content, isFile); len(images) > 0 {
		// The number of a deleted image is free again.
		s.pastes = slices.DeleteFunc(s.pastes, func(p pasteBlock) bool { return !strings.Contains(string(s.buf), p.token) })
		for _, path := range images {
			s.insertPaste(imageBlock(s.newImageToken(s.expandPastes()+s.queuedImages), path))
		}
		return
	}
	if !isLargePaste(content) {
		if s.byteLen()+len(content) > MaxBytes {
			return
		}
		s.cursor = s.snapOutOfPaste(s.cursor, 1)
		if !s.pasted || s.cursor < s.pasteMin {
			s.pasteMin = s.cursor
		}
		s.pasted = true
		for _, r := range content {
			s.insertRawRune(r)
		}
		return
	}
	lines := strings.Count(content, "\n") + 1
	s.pasteSeq++
	var token string
	if lines > 1 {
		token = fmt.Sprintf("[Pasted #%d: %d lines]", s.pasteSeq, lines)
	} else {
		token = fmt.Sprintf("[Pasted #%d: %d chars]", s.pasteSeq, len([]rune(content)))
	}
	s.insertPaste(pasteBlock{token: token, content: content})
}

func (s *editState) insertPaste(p pasteBlock) {
	if s.expandedByteLen()+len(p.content) > MaxBytes {
		return
	}
	s.cursor = s.snapOutOfPaste(s.cursor, 1)
	if !s.pasted || s.cursor < s.pasteMin {
		s.pasteMin = s.cursor
	}
	s.pasted = true
	s.pastes = append(s.pastes, p)
	for _, r := range p.token {
		s.insertRawRune(r)
	}
}

func (s *editState) expandedByteLen() int {
	n := s.byteLen()
	for _, p := range s.pastes {
		if strings.Contains(string(s.buf), p.token) {
			n += len(p.content) - len(p.token)
		}
	}
	return n
}

// expandPastes replaces placeholders in a single pass over the original buffer
// so literal placeholder text inside one paste cannot trigger another.
func (s *editState) expandPastes() string {
	text := string(s.buf)
	if len(s.pastes) == 0 {
		return text
	}
	used := make([]bool, len(s.pastes))
	var b strings.Builder
	for i := 0; i < len(text); {
		matched := -1
		for j, p := range s.pastes {
			if !used[j] && p.token != "" && strings.HasPrefix(text[i:], p.token) {
				matched = j
				break
			}
		}
		if matched >= 0 {
			used[matched] = true
			b.WriteString(s.pastes[matched].content)
			i += len(s.pastes[matched].token)
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// pasteSpans returns rune ranges [start, end) of active placeholders in buf
// in the same single-pass order as expandPastes.
func (s *editState) pasteSpans() [][2]int {
	if len(s.pastes) == 0 {
		return nil
	}
	used := make([]bool, len(s.pastes))
	var spans [][2]int
	for i := 0; i < len(s.buf); {
		matched := -1
		for j, p := range s.pastes {
			if !used[j] && p.token != "" && runesHasPrefix(s.buf[i:], p.token) {
				matched = j
				break
			}
		}
		if matched >= 0 {
			used[matched] = true
			n := utf8.RuneCountInString(s.pastes[matched].token)
			spans = append(spans, [2]int{i, i + n})
			i += n
			continue
		}
		i++
	}
	return spans
}

func runesHasPrefix(buf []rune, prefix string) bool {
	i := 0
	for _, r := range prefix {
		if i >= len(buf) || buf[i] != r {
			return false
		}
		i++
	}
	return true
}

// stepLeft moves one rune left, jumping across an entire placeholder token.
func (s *editState) stepLeft() int {
	if s.cursor <= 0 {
		return 0
	}
	target := s.cursor - 1
	for _, sp := range s.pasteSpans() {
		if target >= sp[0] && target < sp[1] {
			return sp[0]
		}
	}
	return target
}

// stepRight moves one rune right, jumping across an entire placeholder token.
func (s *editState) stepRight() int {
	if s.cursor >= len(s.buf) {
		return len(s.buf)
	}
	target := s.cursor + 1
	for _, sp := range s.pasteSpans() {
		if target > sp[0] && target <= sp[1] {
			return sp[1]
		}
	}
	return target
}

// snapOutOfPaste keeps pos outside the interior of any placeholder token.
func (s *editState) snapOutOfPaste(pos, dir int) int {
	for _, sp := range s.pasteSpans() {
		if pos > sp[0] && pos < sp[1] {
			if dir < 0 {
				return sp[0]
			}
			return sp[1]
		}
	}
	return pos
}
