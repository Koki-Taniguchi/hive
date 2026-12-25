package lineinput

import (
	"fmt"
	"slices"
	"strings"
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

func (s *editState) expandPastes() string {
	text := string(s.buf)
	for _, p := range s.pastes {
		text = strings.Replace(text, p.token, p.content, 1)
	}
	return text
}

// backspaceStart also takes a whole placeholder. What is left of a partly
// deleted one would be sent without its content.
func (s *editState) backspaceStart() int {
	before := string(s.buf[:s.cursor])
	for _, p := range s.pastes {
		if strings.HasSuffix(before, p.token) {
			return s.cursor - len(p.token) // ASCII
		}
	}
	return s.cursor - 1
}
