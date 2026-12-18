package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSubmissionWithAndWithoutAttachments(t *testing.T) {
	c := Submission{Key: "id", Project: "/p", Text: "hello"}
	// Receipts hash this representation, including field order.
	const original = `{"key":"id","project":"/p","text":"hello"}`
	if raw, err := json.Marshal(c); err != nil || string(raw) != original {
		t.Fatal(string(raw), err)
	}
	const withFiles = `{"key":"id","project":"/p","text":"hello","files":{"directory":"/p","items":[{"path":"source","text":"snapshot"}]}}`
	var next Submission
	if err := json.Unmarshal([]byte(withFiles), &next); err != nil || next == c || next.Files.Empty() {
		t.Fatal(next, err)
	}
	if raw, err := json.Marshal(next); err != nil || string(raw) != withFiles {
		t.Fatal(string(raw), err)
	}
	if err := next.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, scratch := range []bool{false, true} {
		future := next
		future.Worktree, future.Scratch = !scratch, scratch
		if scratch {
			future.Project = ""
		}
		if err := future.Validate(); err != ErrAttachmentWorkspace {
			t.Fatal(future, err)
		}
	}
	v := Turn{Prompt: next.Text, Files: next.Files.References()}
	if raw, err := json.Marshal(v); err != nil || !strings.Contains(string(raw), `"files":[{"path":"source"}]`) || strings.Contains(string(raw), "snapshot") {
		t.Fatal(string(raw), err)
	}
	next.Files = c.Files
	if next != c {
		t.Fatal(next, c)
	}
}
