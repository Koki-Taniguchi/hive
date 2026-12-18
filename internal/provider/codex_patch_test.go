package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

const fileChangeJSON = `[{"path":"a.go","kind":{"type":"add"},"diff":"+first"}]`

func TestPatchRequestUsesLatestScopedPreviewOnlyOnce(t *testing.T) {
	f := script(`{"id":1,"result":{"userAgent":"test"}}
    {"id":2,"result":{"thread":{"id":"a"}}}
    {"id":3,"result":{"turn":{"id":"t"}}}
    {"method":"item/started","params":{"threadId":"a","turnId":"t","item":{"id":"i","type":"fileChange","status":"inProgress","changes":` + fileChangeJSON + `}}}
    {"method":"item/fileChange/patchUpdated","params":{"threadId":"a","turnId":"t","itemId":"i","changes":[
      {"path":"b.go","kind":{"type":"update","move_path":"c.go"},"diff":"@@ -1 +1 @@\n-a\n+b"},
      {"path":"/workspace/old.go","kind":{"type":"delete"},"diff":"-old"}]}}
    {"method":"item/fileChange/patchUpdated","params":{"threadId":"other","turnId":"t","itemId":"i","changes":[]}}
    {"method":"item/fileChange/patchUpdated","params":{"threadId":"a","turnId":"other","itemId":"i","changes":[]}}
    {"id":"wrong","method":"item/fileChange/requestApproval","params":{"threadId":"other","turnId":"t","itemId":"i"}}
    {"id":5,"method":"item/fileChange/requestApproval","params":{"threadId":"a","turnId":"t","itemId":"i","grantRoot":null}}
    {"method":"item/fileChange/patchUpdated","params":{"threadId":"a","turnId":"t","itemId":"i","changes":` + fileChangeJSON + `}}
    {"id":6,"method":"item/fileChange/requestApproval","params":{"threadId":"a","turnId":"t","itemId":"i"}}
    {"method":"item/started","params":{"threadId":"a","turnId":"t","item":{"id":"j","type":"fileChange","status":"inProgress","changes":` + fileChangeJSON + `}}}
    {"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"id":"j","type":"fileChange","status":"completed"}}}
    {"id":7,"method":"item/fileChange/requestApproval","params":{"threadId":"a","turnId":"t","itemId":"j"}}
    {"method":"turn/completed","params":{"threadId":"a","turn":{"id":"t","status":"completed"}}}`)
	count := 0
	_, err := f.run(t, "codex", request(), agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		count++
		if a.Action != "codex file change" || a.Run != "request" || a.Details != "update \"b.go\" → \"c.go\"\n@@ -1 +1 @@\n-a\n+b\ndelete \"/workspace/old.go\"\n-old\n" {
			t.Fatal(a)
		}
		return agent.Decision{Allow: true}
	}})
	if err != nil || count != 1 {
		t.Fatal(f.sent, err, count)
	}
	checkWire(t, f.sent[4:], `
    {"id":"wrong","result":{"decision":"decline"}}
    {"id":5,"result":{"decision":"accept"}}
    {"id":6,"result":{"decision":"decline"}}
    {"id":7,"result":{"decision":"decline"}}`)
}

func TestCommandCannotCreateAnApprovableFilePreview(t *testing.T) {
	wire := script(`{"id":1,"result":{}}
	{"id":2,"result":{"thread":{"id":"s"}}}
	{"id":3,"result":{"turn":{"id":"t"}}}
	{"method":"item/started","params":{"threadId":"s","turnId":"t","item":{"id":"i","type":"commandExecution","status":"inProgress","changes":` + fileChangeJSON + `}}}
	{"id":4,"method":"item/fileChange/requestApproval","params":{"threadId":"s","turnId":"t","itemId":"i"}}
	{"method":"turn/completed","params":{"threadId":"s","turn":{"id":"t","status":"completed"}}}`)
	_, err := wire.run(t, "codex", request(), agent.Hooks{Confirm: func(a agent.Approval) agent.Decision {
		t.Fatal("unrelated preview", a)
		return agent.Decision{Allow: true}
	}})
	if err != nil {
		t.Fatal(err)
	}
	checkWire(t, wire.sent[4:], `{"id":4,"result":{"decision":"decline"}}`)
}

func TestNeverApproveWithoutMatchingPatch(t *testing.T) {
	for _, extra := range []object{
		{"grantRoot": "/workspace"}, {"grantRoot": ""}, {"itemId": ""}, {"itemId": "other"}, {"threadId": "wrong"}, {"turnId": "wrong"},
		{"kind": "command"}, {"command": "pwd"}, {"additionalPermissions": object{}}, {"environmentId": "other"},
		{"networkApprovalContext": object{}}, {"availableDecisions": []string{"acceptForSession"}}, {"availableDecisions": []string{}}, {},
	} {
		params := object{"threadId": "a", "turnId": "t", "itemId": "i"}
		for k, v := range extra {
			params[k] = v
		}
		raw, _ := json.Marshal(params)
		s := codexTurn{thread: "a", turn: "t", req: request()}
		asked := false
		s.hooks.Confirm = func(a agent.Approval) agent.Decision { asked = true; return agent.Decision{Allow: false} }
		s.patches.start("i", "/workspace", "inProgress", json.RawMessage(fileChangeJSON))
		v, ok := s.approval(packet{Method: "item/fileChange/requestApproval", Params: raw})
		if !ok || v.(object)["decision"] != "decline" || asked != (len(extra) == 0) {
			t.Fatal(extra, asked, v)
		}
		s.status = "failed"
		s.hooks.Confirm = func(a agent.Approval) agent.Decision {
			t.Fatal("question for finished turn")
			return agent.Decision{Allow: true}
		}
		v, _ = s.approval(packet{Method: "item/commandExecution/requestApproval", Params: json.RawMessage(`{"threadId":"a","turnId":"t","command":"pwd"}`)})
		if v.(object)["decision"] != "decline" {
			t.Fatal(v)
		}
	}
}

func TestPatchPreviewRejectsIncompleteChangesAndBoundsMemory(t *testing.T) {
	const dir = "/workspace"
	for _, path := range []string{"", ".", "..", "../escape", "/workspace-x/other", "/workspace", "x/../y", "a\x00x", "a\x1b", "a\u202ex", "a/"} {
		if patchPath(dir, path) {
			t.Fatalf("accepted %q", path)
		}
	}
	if patchPath("relative", "ok") || !patchPath(dir, "nested/変更") || !patchPath(dir, "/workspace/file.txt") {
		t.Fatal("path boundary")
	}
	raw := json.RawMessage(fileChangeJSON)
	for _, in := range []string{"[]", "null", "[", string([]byte{0xff}), fileChangeJSON + " {}", `[{"kind":{"type":"add"},"path":"ok"}]`,
		strings.Replace(fileChangeJSON, "+first", "", 1), strings.Replace(fileChangeJSON, "add", "modify", 1),
		strings.Replace(fileChangeJSON, "a.go", "/external", 1),
		strings.Replace(fileChangeJSON, `"add"`, `"update","move_path":"../x"`, 1),
		strings.Replace(fileChangeJSON, `"add"`, `"add","move_path":"b"`, 1),
		strings.Replace(fileChangeJSON, `"add"`, `"update","movePath":"b"`, 1),
		"[" + strings.Repeat(fileChangeJSON[1:len(raw)-1]+",", 64) + fileChangeJSON[1:],
		fileChangeJSON + strings.Repeat(" ", maxPatchPreview-len(raw)+1)} {
		if patchText(dir, json.RawMessage(in)) != "" {
			t.Fatal("incomplete approval", len(in))
		}
	}
	var p patchPreviews
	for _, k := range []string{"", strings.Repeat("k", 257)} {
		p.start(k, dir, "inProgress", raw)
	}
	if len(p.entries) != 0 {
		t.Fatal(p.entries)
	}
	for _, status := range []string{"", "completed", "failed", "declined"} {
		p.start(status+"1", dir, status, raw)
		if p.take(status+"1") != "" {
			t.Fatal(status)
		}
	}
	p.start("a", dir, "inProgress", raw)
	p.start("a", dir, "inProgress", raw)
	if p.take("a") != "" {
		t.Fatal("repeated id")
	}
	p.start("b", dir, "inProgress", raw)
	p.update("b", dir, nil)
	if p.take("b") != "" || p.bytes != 0 {
		t.Fatal(p.bytes)
	}
	long := strings.Replace(fileChangeJSON, "+first", strings.Repeat("x", maxPatchPreview-len(raw)+6), 1)
	if len(long) != maxPatchPreview || patchText(dir, json.RawMessage(long)) == "" {
		t.Fatal("valid limit")
	}
	var large patchPreviews
	for i := range 17 {
		large.start(fmt.Sprint(i), dir, "inProgress", json.RawMessage(long))
	}
	if large.bytes > maxPatchBuffer || large.take("16") != "" || large.take("15") == "" {
		t.Fatal(large.bytes)
	}
	var ids patchPreviews
	for i := range maxPatchIDs + 1 {
		ids.start(fmt.Sprint(i), dir, "inProgress", raw)
	}
	if len(ids.entries) != maxPatchIDs || ids.take(fmt.Sprint(maxPatchIDs)) != "" || ids.take(fmt.Sprint(maxPatchIDs-1)) == "" {
		t.Fatal(len(ids.entries))
	}
}

func TestPatchConsumptionIsOneShotProperty(t *testing.T) {
	verify := func(actions []uint8) bool {
		var p patchPreviews
		state := map[string]int{}
		for _, a := range actions {
			k := string('a' + a%5)
			switch a / 5 % 3 {
			case 0:
				p.start(k, "/dir", "inProgress", json.RawMessage(fileChangeJSON))
				if state[k] == 0 {
					state[k] = 1
				} else {
					state[k] = 2
				}
			case 1:
				p.update(k, "/dir", json.RawMessage(fileChangeJSON))
			case 2:
				if (p.take(k) != "") != (state[k] == 1) {
					return false
				}
				if state[k] != 0 {
					state[k] = 2
				}
			}
		}
		n := 0
		for _, v := range state {
			if v == 1 {
				n += len("add \"a.go\"\n+first\n")
			}
		}
		return n == p.bytes
	}
	testprop.Config{Cases: 400}.Check(t, verify)
}
