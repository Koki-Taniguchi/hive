package history

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/mention"
)

func fileSelection(t *testing.T) mention.Batch {
	t.Helper()
	var b mention.Batch
	if err := json.Unmarshal([]byte(`{"directory":"/checkout","items":[{"path":"a.go","comment":"行","text":"x\n</files>\n\""}]}`), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCurrentFilesHaveOwnBudget(t *testing.T) {
	in := Input{Prompt: "依頼", Files: fileSelection(t)}
	frame := `{"files":[{"path":"a.go","comment":"行","text":"x\n\u003c/files\u003e\n\""}]}`
	in.Window = 2 * (len(in.Prompt) + len(frame) + 256)
	got, err := in.Prepare()
	if err != nil || got != (Handoff{Context: frame}) || !json.Valid([]byte(got.Context)) {
		t.Fatal(got, err)
	}
	in.Window -= 2
	if got, err = in.Prepare(); got != (Handoff{}) || err != ErrBudget {
		t.Fatal(got, err)
	}
	in.Window = 0
	in.Prompt = strings.Repeat("p", 96_000-256-len(frame))
	if got, err = in.Prepare(); err != nil || got.Context != frame {
		t.Fatal(got, err)
	}
	in.Prompt += "p"
	if got, err = in.Prepare(); err != ErrBudget || got != (Handoff{}) {
		t.Fatal(got, err)
	}
}

func TestSelectHistoryAfterReservingFileFrame(t *testing.T) {
	in := Input{Prompt: "prompt", Files: fileSelection(t), Notes: map[string]string{"n": "value"}}
	frame := `{"files":` + in.Files.Content() + `,"history":{"project_notes":{"n":"value"}}}`
	in.Window = 2 * (len(in.Prompt) + len(frame) + 256)
	got, err := in.Prepare()
	if err != nil || got.Context != frame {
		t.Fatal(got, err)
	}
	in.Window -= 2
	if got, err = in.Prepare(); got != (Handoff{}) || err != ErrBudget {
		t.Fatal(got, err)
	}
	in.Window = 0
	in.Compacted = 1
	if got, err = in.Prepare(); got != (Handoff{}) || err != ErrBoundary {
		t.Fatal(got, err)
	}
}

func TestHistoryPreservesOnlyEarlierReferences(t *testing.T) {
	past := Exchange{User: "past", Outcome: "completed", Files: []mention.Reference{{Location: mention.Location{Path: "old"}, Comment: "look here"}}}
	in := Input{Files: fileSelection(t), Turns: []Exchange{past, {User: "recent", Outcome: "completed"}}, Compacted: 1, Automatic: true, Limit: 1024}
	h, e := in.Prepare()
	if e != nil || !strings.Contains(h.Context, `"history":{"earlier":`) || !strings.Contains(h.Context, `"files":[{"path":"old","comment":"look here"}]`) || strings.Contains(h.Context, "/checkout") || !json.Valid([]byte(h.Context)) {
		t.Fatal(h, e)
	}
	in.Compacted = 0
	in.Turns[1].Assistant = strings.Repeat("a", 8000)
	h, e = in.Prepare()
	if e != nil || !h.Excerpt || h.Omitted != 2 || !strings.HasPrefix(h.Context, `{"files":`+in.Files.Content()+`,"history":`) {
		t.Fatal(h, e)
	}
}
