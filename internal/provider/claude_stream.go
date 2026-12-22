package provider

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// claudeStream reconciles partial events with the complete messages that
// repeat them. Reply text after start was streamed but not yet confirmed.
// A retry starts the message again, but its first attempt is already on
// screen: while abandoned is set, the text after start is a prefix of it.
type claudeStream struct {
	out       *answer
	hooks     agent.Hooks
	start     int
	message   int  // where the current message starts
	confirmed bool // a complete block of it arrived
	abandoned string
	thought   []byte
}

func (s *claudeStream) event(raw json.RawMessage) error {
	var e struct {
		Type  string
		Delta struct{ Type, Text, Thinking string }
	}
	if json.Unmarshal(raw, &e) != nil {
		return nil // the complete message still follows
	}
	switch e.Type {
	case "message_start":
		s.restart()
	case "message_stop":
		s.settle()
	case "content_block_delta":
		switch e.Delta.Type {
		case "text_delta":
			return s.text(e.Delta.Text)
		case "thinking_delta":
			s.hooks.Think(e.Delta.Thinking)
			s.thought = append(s.thought, e.Delta.Thinking...)
		}
	case "content_block_stop":
		s.endThought()
	}
	return nil
}

func (s *claudeStream) pending() string { return string(s.out.body.Bytes()[s.start:]) }

// settle drops what a finished retry did not repeat of the first attempt.
func (s *claudeStream) settle() {
	if s.confirmed && s.pending() == "" {
		s.abandoned = ""
	}
}

func (s *claudeStream) restart() {
	s.settle()
	s.endThought()
	s.thought = nil
	s.message, s.confirmed = s.start, false
	if s.abandoned == "" {
		s.abandoned = s.pending()
	}
	s.out.body.Truncate(s.start)
}

func (s *claudeStream) text(delta string) error {
	if s.abandoned == "" {
		return appendText(s.out, s.hooks, delta)
	}
	if err := appendText(s.out, agent.Hooks{}, delta); err != nil {
		return err
	}
	if text := s.pending(); !strings.HasPrefix(s.abandoned, text) {
		s.show(s.abandoned, text)
		s.abandoned = ""
	}
	return nil
}

// show writes what the screen lacks. Text already shown cannot be withdrawn,
// so a different version starts a new paragraph.
func (s *claudeStream) show(shown, text string) {
	if rest, ok := strings.CutPrefix(text, shown); ok {
		s.hooks.Write(rest)
	} else if !strings.HasPrefix(shown, text) {
		s.hooks.Write("\n\n" + text)
	}
}

// complete confirms one text block. Without partial events nothing is
// pending and the whole block is new.
func (s *claudeStream) complete(text string) error {
	if text == "" {
		return nil
	}
	pending, shown := s.pending(), s.abandoned
	if shown == "" {
		shown = pending
	}
	// Later blocks of the same message may already follow this one.
	if !strings.HasPrefix(pending, text) {
		missing, ok := strings.CutPrefix(text, pending)
		if !ok {
			s.out.body.Truncate(s.start)
			missing = text
		}
		if err := appendText(s.out, agent.Hooks{}, missing); err != nil {
			return err
		}
	}
	s.start += len(text)
	s.confirmed = true
	rest, ok := strings.CutPrefix(shown, text)
	if !ok {
		s.show(shown, text)
	}
	if s.abandoned != "" {
		s.abandoned = rest
		if !ok {
			s.abandoned = ""
		}
	}
	return nil
}

// finish replaces partial text that no message confirmed. The result may
// repeat the blocks before it.
func (s *claudeStream) finish(result string) error {
	s.settle()
	pending := s.pending()
	if strings.TrimSpace(result) == "" || s.out.body.Len() > 0 && pending == "" && s.abandoned == "" {
		return nil
	}
	if rest, ok := strings.CutPrefix(result, string(s.out.body.Bytes()[s.message:s.start])); ok && strings.HasPrefix(rest, pending) {
		result = rest
	}
	if err := s.complete(result); err != nil {
		return err
	}
	s.out.body.Truncate(s.start)
	return nil
}

// keep saves partial text when no complete message can replace it.
func (s *claudeStream) keep() {
	if s.abandoned != "" {
		s.out.body.Truncate(s.start)
		s.out.body.WriteString(s.abandoned)
		s.abandoned = ""
	}
	s.start = s.out.body.Len()
}

func (s *claudeStream) endThought() {
	if len(s.thought) > 0 && !bytes.HasSuffix(s.thought, []byte("\n")) {
		s.hooks.Think("\n")
		s.thought = append(s.thought, '\n')
	}
}

func (s *claudeStream) completeThought(text string) {
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	shown := string(s.thought)
	if rest, ok := strings.CutPrefix(shown, text); ok {
		s.thought = []byte(rest)
		return
	}
	rest, ok := strings.CutPrefix(text, shown)
	if !ok {
		s.endThought()
		rest = text
	}
	s.hooks.Think(rest)
	s.thought = nil
}
