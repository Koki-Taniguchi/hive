package provider

import (
	"bytes"
	"encoding/base64"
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
	thought   []byte // shown, but not confirmed by a complete block
	// A thinking block may turn out to be a progress note. Its text is held
	// until the signature at its end tells, unless it is surely reasoning.
	held      []byte
	reasoning bool
	signature string
}

func (s *claudeStream) event(raw json.RawMessage) error {
	var e struct {
		Type  string
		Delta struct {
			Type, Text, Thinking, Signature string
			Estimate                        *int `json:"estimated_tokens"`
		}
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
			s.think(e.Delta.Thinking, e.Delta.Estimate != nil)
		case "signature_delta":
			s.signature += e.Delta.Signature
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
	s.endThought()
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
	s.release()
	if s.abandoned != "" {
		s.out.body.Truncate(s.start)
		s.out.body.WriteString(s.abandoned)
		s.abandoned = ""
	}
	s.start = s.out.body.Len()
}

// maxNote bounds how much of a block without token estimates is held.
const maxNote = 1 << 10

// Only reasoning carries token estimates, so it streams as it arrives.
func (s *claudeStream) think(delta string, estimated bool) {
	s.held = append(s.held, delta...)
	s.reasoning = s.reasoning || estimated || len(s.held) > maxNote
	if s.reasoning {
		s.release()
	}
}

func (s *claudeStream) release() {
	s.hooks.Think(string(s.held))
	s.thought = append(s.thought, s.held...)
	s.held = nil
}

// narrates reports that a thinking block is a progress note to the user. With
// summarized thinking the API documents no marker for it, but the opaque
// signature starts with the kind of the block. Anything else is reasoning, so
// a change of that format only costs the separate style.
func narrates(signature string) bool {
	head, _ := base64.StdEncoding.DecodeString(signature[:min(len(signature), 64)])
	return bytes.Contains(head, []byte("\x42\x09narration"))
}

func (s *claudeStream) narrate(text string) {
	s.held = nil
	s.closeLine()
	s.hooks.Narrate(text)
}

func (s *claudeStream) closeLine() {
	if len(s.thought) > 0 && !bytes.HasSuffix(s.thought, []byte("\n")) {
		s.hooks.Think("\n")
		s.thought = append(s.thought, '\n')
	}
}

// endThought ends a block that its complete message has yet to confirm.
func (s *claudeStream) endThought() {
	if len(s.held) > 0 && narrates(s.signature) {
		text := wholeLines(string(s.held))
		s.narrate(text)
		s.thought = append(s.thought, text...)
	}
	s.release()
	s.closeLine()
	s.reasoning, s.signature = false, ""
}

func wholeLines(text string) string {
	if strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

func (s *claudeStream) completeThought(text, signature string) {
	text = wholeLines(text)
	if rest, ok := strings.CutPrefix(string(s.thought), text); ok {
		s.thought = []byte(rest)
		return
	}
	if !s.reasoning && narrates(signature) {
		if !strings.HasPrefix(text, string(s.held)) {
			s.release()
		}
		s.narrate(text)
		s.thought = nil
		return
	}
	s.release()
	rest, ok := strings.CutPrefix(text, string(s.thought))
	if !ok {
		s.closeLine()
		rest = text
	}
	s.hooks.Think(rest)
	s.thought = nil
}
