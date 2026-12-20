package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManageWorkflowsCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	ctx := context.Background()
	stub := &stubHost{reply: "step done"}

	wfFile := filepath.Join(t.TempDir(), "wf.json")
	raw := `{
		"id": "wf-demo",
		"name": "Demo Flow",
		"project": "` + proj + `",
		"steps": [
			{"id": "gate", "kind": "approval", "question": "Proceed?", "output_key": "note"},
			{"id": "work", "kind": "agent", "prompt": "Run with {{note}}", "output_key": "res"}
		]
	}`
	if err := os.WriteFile(wfFile, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := manageWorkflows(ctx, home, []string{"add", "--file", wfFile}, stub, &out); err != nil {
		t.Fatalf("add: %v", err)
	}
	out.Reset()
	if err := manageWorkflows(ctx, home, []string{"list"}, stub, &out); err != nil || !strings.Contains(out.String(), "wf-demo") {
		t.Fatalf("list: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := manageWorkflows(ctx, home, []string{"run", "wf-demo"}, stub, &out); err != nil || !strings.Contains(out.String(), "waiting_approval") {
		t.Fatalf("run: %q err=%v", out.String(), err)
	}
	runID := strings.Fields(out.String())[1]

	out.Reset()
	if err := manageWorkflows(ctx, home, []string{"approve", runID, "--answer", "go"}, stub, &out); err != nil || !strings.Contains(out.String(), "completed") {
		t.Fatalf("approve: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := manageWorkflows(ctx, home, []string{"runs", "wf-demo"}, stub, &out); err != nil || !strings.Contains(out.String(), runID) {
		t.Fatalf("runs: %q err=%v", out.String(), err)
	}
	out.Reset()
	if err := manageWorkflows(ctx, home, []string{"delete", "wf-demo"}, stub, &out); err != nil {
		t.Fatalf("delete: %v", err)
	}
}
