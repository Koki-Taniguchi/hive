package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
)

// A bounded import keeps the opening request and the most recent suffix.
// The digest includes omitted messages to detect rewrites or branch changes.
type Cursor struct {
	Read   int    `json:"read"`
	Digest string `json:"digest"`
}
type Selection struct {
	Messages        []Message
	Cursor          Cursor
	Omitted         int
	gapAfterOpening bool
}

// Leave space in a journal record for 200 anchors and for escaping.
// This budget applies to serialized text, not to raw CLI file size.
const MaxSelectedBytes = 6 << 20

func (s Session) Select(previous Cursor) (Selection, error) {
	return s.selectWithin(previous, MaxMessages, MaxSelectedBytes)
}
func (s Session) selectWithin(prev Cursor, limit, budget int) (Selection, error) {
	if len(s.messages) == 0 {
		return Selection{}, ErrEmpty
	}
	if prev.Read < 0 || prev.Read > len(s.messages) || prev.Read == 0 && prev.Digest != "" {
		return Selection{}, ErrChanged
	}
	h := sha256.New()
	sizes := make([]int, len(s.messages))
	for i, m := range s.messages {
		data, _ := json.Marshal(m)
		h.Write(data)
		sizes[i] = len(data)
		if i+1 == prev.Read && fmt.Sprintf("%x", h.Sum(nil)) != prev.Digest {
			return Selection{}, ErrChanged
		}
	}
	out := Selection{Cursor: Cursor{Read: len(s.messages), Digest: fmt.Sprintf("%x", h.Sum(nil))}}
	count := len(s.messages) - prev.Read
	start := prev.Read
	if start == 0 {
		if sizes[0] > budget {
			return Selection{}, ErrSize
		}
		out.Messages = append(out.Messages, s.messages[0])
		budget -= sizes[0]
		start++
	}
	var suffix []Message
	for i := len(s.messages) - 1; i >= start && len(suffix)+len(out.Messages) < limit; i-- {
		if sizes[i] > budget {
			break
		}
		budget -= sizes[i]
		suffix = append(suffix, s.messages[i])
	}
	if len(suffix) == 0 && start < len(s.messages) {
		return Selection{}, ErrSize
	}
	slices.Reverse(suffix)
	out.Messages = append(out.Messages, suffix...)
	out.Omitted = count - len(out.Messages)
	out.gapAfterOpening = prev.Read == 0 && out.Omitted > 0
	return out, nil
}
