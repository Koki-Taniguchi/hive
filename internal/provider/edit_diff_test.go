package provider

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestFileChangeSummary(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"invalid", "{", ""},
		{"empty array", "[]", ""},
		{"blank paths", `[{"path":""}]`, ""},
		{"one", `[{"path":"a.go"}]`, "a.go"},
		{"two", `[{"path":"a.go"},{"path":"b.go"}]`, "a.go, b.go"},
		{"three", `[{"path":"a.go"},{"path":"b.go"},{"path":"c.go"}]`, "a.go, b.go (+1)"},
		{"four", `[{"path":"a.go"},{"path":"b.go"},{"path":"c.go"},{"path":"d.go"}]`, "a.go, b.go (+2)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fileChangeSummary(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestEditDiffPreviewAndACP(t *testing.T) {
	if got := editDiffPreview("Edit", nil); got != "" {
		t.Fatal(got)
	}
	if got := editDiffPreview("Edit", json.RawMessage(`{`)); got != "" {
		t.Fatal(got)
	}
	if got := editDiffPreview("Read", json.RawMessage(`{"file_path":"a.go"}`)); got != "" {
		t.Fatal(got)
	}

	// Edit with context lines trimmed around changed middle line.
	got := editDiffPreview("Edit", json.RawMessage(`{"old_string":"a\nb\nc\nd\n","new_string":"a\nb\nX\nd\n"}`))
	want := " b\n-c\n+X\n d"
	if got != want {
		t.Fatalf("edit diff got:\n%s\nwant:\n%s", got, want)
	}

	// Identical old/new produces empty diff.
	if got := editDiffPreview("Edit", json.RawMessage(`{"old_string":"same","new_string":"same"}`)); got != "" {
		t.Fatal(got)
	}

	// Pi-style oldText / newText with pure addition.
	if got := editDiffPreview("edit", json.RawMessage(`{"oldText":"","newText":"line1\nline2\n"}`)); got != "+line1\n+line2" {
		t.Fatalf("got %q", got)
	}

	// MultiEdit combines hunks with @@ separator and skips empty/invalid.
	if got := editDiffPreview("MultiEdit", json.RawMessage(`{`)); got != "" {
		t.Fatal(got)
	}
	if got := editDiffPreview("MultiEdit", json.RawMessage(`{"edits":[]}`)); got != "" {
		t.Fatal(got)
	}
	got = editDiffPreview("MultiEdit", json.RawMessage(`{"edits":[{"old_string":"a","new_string":"b"},{"old_string":"same","new_string":"same"},{"old_string":"x","new_string":"y"}]}`))
	if got != "-a\n+b\n@@\n-x\n+y" {
		t.Fatalf("multiedit got %q", got)
	}

	// Write tool emits added lines and clips large multi-byte content on a rune boundary.
	if got := editDiffPreview("Write", json.RawMessage(`{`)); got != "" {
		t.Fatal(got)
	}
	if got := editDiffPreview("Write", json.RawMessage(`{"content":""}`)); got != "" {
		t.Fatal(got)
	}
	if got := editDiffPreview("Write", json.RawMessage(`{"content":"hello\nworld"}`)); got != "+hello\n+world" {
		t.Fatalf("write got %q", got)
	}
	big := strings.Repeat("あいうえお\n", 1000)
	rawBig, _ := json.Marshal(map[string]string{"content": big})
	clipped := editDiffPreview("Write", rawBig)
	if len(clipped) > activity.MaxDetail || !utf8.ValidString(clipped) || !strings.HasPrefix(clipped, "+あいうえお") {
		t.Fatalf("clipped len=%d valid=%v", len(clipped), utf8.ValidString(clipped))
	}

	// ACP diff blocks.
	if got := acpEditDiff(nil); got != "" {
		t.Fatal(got)
	}
	if got := acpEditDiff(json.RawMessage(`{`)); got != "" {
		t.Fatal(got)
	}
	got = acpEditDiff(json.RawMessage(`[{"type":"text","text":"ignored"},{"type":"diff","oldText":"foo\nbar","newText":"foo\nbaz"}]`))
	if got != " foo\n-bar\n+baz" {
		t.Fatalf("acp diff got %q", got)
	}
}

func TestEditDiffStreamingAcrossProviders(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		stream := `
{"type":"control_response","response":{"request_id":"init","subtype":"success"}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"e1","name":"Edit","input":{"file_path":"main.go","old_string":"old","new_string":"new"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"e1","content":"updated"}]}}
{"type":"result","subtype":"success","result":"OK"}
`
		for _, details := range []bool{true, false} {
			var got []activity.Event
			_, err := script(stream).run(t, "claude", request(), agent.Hooks{Details: details, Activity: func(e activity.Event) { got = append(got, e) }})
			if err != nil || len(got) != 2 {
				t.Fatalf("details=%v err=%v got=%+v", details, err, got)
			}
			wantOut := ""
			if details {
				wantOut = "-old\n+new"
			}
			if got[1].Output != wantOut {
				t.Fatalf("details=%v output=%q want=%q", details, got[1].Output, wantOut)
			}
		}
	})

	t.Run("pi", func(t *testing.T) {
		stream := `
{"type":"response","id":"state","success":true,"data":{}}
{"type":"tool_execution_start","toolCallId":"e1","toolName":"edit","args":{"path":"main.go","oldText":"a","newText":"b"}}
{"type":"tool_execution_end","toolCallId":"e1","toolName":"edit","isError":false,"result":{"content":[{"type":"text","text":"ok"}]}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}
{"type":"agent_settled"}
{"type":"response","id":"turn","success":true}
`
		var got []activity.Event
		_, err := script(stream).run(t, "pi", request(), agent.Hooks{Details: true, Activity: func(e activity.Event) { got = append(got, e) }})
		if err != nil || len(got) != 2 || got[1].Output != "-a\n+b" {
			t.Fatalf("err=%v got=%+v", err, got)
		}
	})

	t.Run("agy", func(t *testing.T) {
		stream := `
{"id":1,"result":{"protocolVersion":1}}
{"id":2,"result":{"sessionId":"session"}}
{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call","kind":"edit","toolCallId":"e1","status":"in_progress","title":"main.go"}}}
{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call_update","toolCallId":"e1","status":"completed","content":[{"type":"diff","oldText":"before","newText":"after"}]}}}
{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"OK"}}}}
{"id":3,"result":{"stopReason":"end_turn"}}
`
		var got []activity.Event
		_, err := script(stream).run(t, "agy", request(), agent.Hooks{Details: true, Activity: func(e activity.Event) { got = append(got, e) }})
		if err != nil || len(got) != 2 || got[1].Output != "-before\n+after" {
			t.Fatalf("err=%v got=%+v", err, got)
		}
	})

	t.Run("codex", func(t *testing.T) {
		// 1) Patch captured from item/started preview.
		// 2) Patch computed on item/completed when no started preview existed.
		stream := activityCodexOpen + `
{"method":"item/started","params":{"threadId":"native-id","turnId":"T","item":{"type":"fileChange","id":"p1","status":"inProgress","changes":[{"path":"main.go","kind":{"type":"update"},"diff":"@@ -1 +1 @@\n-old\n+new"}]}}}
{"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"type":"fileChange","id":"p1","status":"completed","changes":[{"path":"main.go","kind":{"type":"update"},"diff":"@@ -1 +1 @@\n-old\n+new"}]}}}
{"method":"item/completed","params":{"threadId":"native-id","turnId":"T","item":{"type":"fileChange","id":"p2","status":"completed","changes":[{"path":"other.go","kind":{"type":"add"},"diff":"+hello"}]}}}
` + activityCodexEnd
		req := request()
		req.Dir = "/workspace"
		var got []activity.Event
		_, err := script(stream).run(t, "codex", req, agent.Hooks{Details: true, Activity: func(e activity.Event) { got = append(got, e) }})
		if err != nil || len(got) != 3 {
			t.Fatalf("err=%v got=%+v", err, got)
		}
		if got[0].Input != "main.go" || !strings.Contains(got[1].Output, "+new") {
			t.Fatalf("p1 events=%+v", got[:2])
		}
		if got[2].Input != "other.go" || !strings.Contains(got[2].Output, "+hello") {
			t.Fatalf("p2 event=%+v", got[2])
		}
	})
}
