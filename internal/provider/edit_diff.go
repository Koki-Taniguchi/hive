package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
)

// fileChangeSummary extracts a compact list of touched paths from a Codex
// fileChange item's changes array so the activity line shows which files were
// edited even without verbose mode.
func fileChangeSummary(data json.RawMessage) string {
	if len(data) == 0 {
		return ""
	}
	var changes []struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(data, &changes) != nil || len(changes) == 0 {
		return ""
	}
	var paths []string
	for _, ch := range changes {
		if ch.Path != "" {
			paths = append(paths, ch.Path)
		}
	}
	if len(paths) == 0 {
		return ""
	}
	if len(paths) <= 2 {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s, %s (+%d)", paths[0], paths[1], len(paths)-2)
}

// editDiffPreview builds a compact unified-style diff preview from Edit,
// MultiEdit, or Write tool arguments when detail streaming is enabled.
func editDiffPreview(name string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	switch strings.ToLower(name) {
	case "edit":
		var a struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
			OldText   string `json:"oldText"`
			NewText   string `json:"newText"`
		}
		if json.Unmarshal(raw, &a) != nil {
			return ""
		}
		oldS, newS := a.OldString, a.NewString
		if oldS == "" && newS == "" {
			oldS, newS = a.OldText, a.NewText
		}
		return formatTextDiff(oldS, newS)
	case "multiedit":
		var a struct {
			Edits []struct {
				OldString string `json:"old_string"`
				NewString string `json:"new_string"`
			} `json:"edits"`
		}
		if json.Unmarshal(raw, &a) != nil || len(a.Edits) == 0 {
			return ""
		}
		var parts []string
		for _, e := range a.Edits {
			if hunk := formatTextDiff(e.OldString, e.NewString); hunk != "" {
				parts = append(parts, hunk)
			}
		}
		return clipPreview(strings.Join(parts, "\n@@\n"))
	case "write":
		var a struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(raw, &a) != nil || a.Content == "" {
			return ""
		}
		return formatAddedLines(a.Content)
	}
	return ""
}

// acpEditDiff extracts a compact diff preview from ACP tool_call_update content
// blocks when an edit tool emits {"type":"diff","oldText":...,"newText":...}.
func acpEditDiff(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var blocks []struct {
		Type    string `json:"type"`
		OldText string `json:"oldText"`
		NewText string `json:"newText"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, blk := range blocks {
		if blk.Type == "diff" {
			if hunk := formatTextDiff(blk.OldText, blk.NewText); hunk != "" {
				parts = append(parts, hunk)
			}
		}
	}
	return clipPreview(strings.Join(parts, "\n@@\n"))
}

// formatTextDiff trims unchanged leading and trailing lines (keeping 1 line of
// context) and prefixes removed lines with "-" and added lines with "+".
func formatTextDiff(oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	if oldText == "" {
		return formatAddedLines(newText)
	}
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	var b strings.Builder
	if prefix > 0 {
		b.WriteByte(' ')
		b.WriteString(oldLines[prefix-1])
		b.WriteByte('\n')
	}
	for _, line := range oldLines[prefix:oldEnd] {
		b.WriteByte('-')
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, line := range newLines[prefix:newEnd] {
		b.WriteByte('+')
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if oldEnd < len(oldLines) {
		b.WriteByte(' ')
		b.WriteString(oldLines[oldEnd])
		b.WriteByte('\n')
	}
	return clipPreview(strings.TrimSuffix(b.String(), "\n"))
}

func formatAddedLines(text string) string {
	var b strings.Builder
	for i, line := range splitDiffLines(text) {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteByte('+')
		b.WriteString(line)
		if b.Len() >= activity.MaxDetail {
			break
		}
	}
	return clipPreview(b.String())
}

func splitDiffLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func clipPreview(s string) string {
	if len(s) <= activity.MaxDetail {
		return s
	}
	end := activity.MaxDetail
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
