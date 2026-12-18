package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The approval request contains only an item ID. Preserve the exact preview
// from the preceding notification for this turn. Never derive it from a
// working-tree diff, which may include edits made by somebody else.
type patchPreviews struct {
	entries map[string]preview
	bytes   int
}

type preview struct {
	pending bool
	body    string
}

const (
	maxPatchPreview = 64 << 10
	maxPatchBuffer  = 1 << 20
	maxPatchIDs     = 1024
)

func (p *patchPreviews) start(id, root, status string, changes json.RawMessage) {
	if id == "" || len(id) > 256 {
		return
	}
	if _, seen := p.entries[id]; seen {
		p.take(id)
		return
	}
	if len(p.entries) >= maxPatchIDs {
		return
	}
	if p.entries == nil {
		p.entries = make(map[string]preview)
	}
	p.entries[id] = preview{pending: status == "inProgress"}
	p.update(id, root, changes)
}

func (p *patchPreviews) update(id, root string, changes json.RawMessage) {
	old := p.entries[id]
	if !old.pending {
		return
	}
	p.bytes -= len(old.body)
	// An incomplete or oversized replacement invalidates the old preview.
	body := patchText(root, changes)
	if p.bytes+len(body) > maxPatchBuffer {
		body = ""
	}
	p.bytes += len(body)
	p.entries[id] = preview{pending: true, body: body}
}

func (p *patchPreviews) take(id string) string {
	old, seen := p.entries[id]
	if !seen {
		return ""
	}
	p.bytes -= len(old.body)
	p.entries[id] = preview{}
	return old.body
}

type fileChange struct {
	Path string
	Kind struct {
		Type string
		Move *string `json:"move_path"`
	}
	Diff *string
}

func patchPath(root, name string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(name) != name ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }) {
		return false
	}
	if filepath.IsAbs(name) {
		var err error
		name, err = filepath.Rel(root, name)
		if err != nil {
			return false
		}
	}
	return name != "." && filepath.IsLocal(name)
}

func patchText(root string, data json.RawMessage) string {
	if len(data) > maxPatchPreview || !utf8.Valid(data) {
		return ""
	}
	var changes []fileChange
	parser := json.NewDecoder(bytes.NewReader(data))
	parser.DisallowUnknownFields()
	if !json.Valid(data) || parser.Decode(&changes) != nil || len(changes) > 64 {
		return ""
	}
	var text strings.Builder
	for _, change := range changes {
		kind := change.Kind
		if !patchPath(root, change.Path) || change.Diff == nil || *change.Diff == "" {
			return ""
		}
		if kind.Type != "add" && kind.Type != "update" && kind.Type != "delete" {
			return ""
		}
		fmt.Fprintf(&text, "%s %q", kind.Type, change.Path)
		if kind.Move != nil {
			if kind.Type != "update" || !patchPath(root, *kind.Move) {
				return ""
			}
			fmt.Fprintf(&text, " → %q", *kind.Move)
		}
		text.WriteByte('\n')
		text.WriteString(*change.Diff)
		text.WriteByte('\n')
	}
	return text.String()
}
