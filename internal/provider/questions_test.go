package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestQuestionsPreserveIDsAndOriginalOptions(t *testing.T) {
	const questions = `[{"id":"ID.1","header":"API","question":"Choose?","options":[{"label":"A","description":"first"},{"label":"B","description":"second"}]},{"id":"Q2","header":"Name","question":"New name?","isOther":true,"options":[{"label":"other","description":"hint"}]},{"id":"Q3","header":"Details","question":"Other notes?"}]`
	f := script(`{"id":1,"result":{}}
 {"id":2,"result":{"thread":{"id":"thread"}}}
 {"id":3,"result":{"turn":{"id":"turn"}}}
 {"id":0,"method":"item/tool/requestUserInput","params":{"threadId":"thread","turnId":"turn","itemId":"item","isBlocking":true,"questions":` + questions + `}}
 {"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"turn","status":"completed"}}}`)
	total := 0
	_, err := f.run(t, "codex", request(), agent.Hooks{Input: func(q agent.Question) []string {
		total++
		if !q.ConfirmSend || q.Run != "request" || q.Origin != "codex" || q.Multiple || (q.Header != "API") != q.Freeform {
			t.Fatal(q)
		}
		switch q.Text {
		case "Choose?":
			if q.Options[1].Description != "second" {
				t.Fatal(q.Options)
			}
			return []string{q.Options[1].Label}
		case "New name?":
			return []string{"hive"}
		case "Other notes?":
			return []string{"yes"}
		}
		t.Fatal(q)
		return nil
	}})
	if err != nil || total != 3 {
		t.Fatal(total, err)
	}
	checkWire(t, f.sent[4:], `{"id":0,"result":{"answers":{"ID.1":{"answers":["B"]},"Q2":{"answers":["hive"]},"Q3":{"answers":["yes"]}}}}`)
}

func TestCodexQuestionRefusals(t *testing.T) {
	current := object{"threadId": "t", "turnId": "u", "itemId": "i", "isBlocking": true}
	good := object{"id": "x", "question": "name?"}
	makeRaw := func(extra object) json.RawMessage {
		body := object{"questions": []object{good}}
		for k, v := range current {
			body[k] = v
		}
		for k, v := range extra {
			body[k] = v
		}
		b, _ := json.Marshal(body)
		return b
	}
	s := codexTurn{thread: "t", turn: "u", req: request(), hooks: agent.Hooks{Input: func(q agent.Question) []string { t.Fatal("unexpected question", q); return nil }}}
	for _, extra := range []object{
		{"threadId": "other"}, {"turnId": "other"}, {"itemId": " "}, {"isBlocking": false}, {"isBlocking": "yes"},
		{"questions": "invalid"}, {"questions": nil}, {"questions": []object{good, good}},
		{"questions": []object{good, {"id": "y", "question": "   "}}},
		{"questions": []object{good, {"id": "y", "question": "another?", "options": []object{{"label": "A"}, {"label": "A"}}}}},
		{"questions": []object{good, {"id": "y", "isSecret": true, "question": "password?"}}},
		{"questions": []object{{"question": "no id"}}}, {"questions": []object{{"id": "x"}}},
		{"questions": []object{{"id": "x", "question": "?", "multiSelect": true}}},
		{"questions": []object{{"id": strings.Repeat("i", 513), "question": "?"}}},
		{"questions": make([]object, 5)},
	} {
		body := makeRaw(extra)
		out, ok := s.approval(packet{Method: "item/tool/requestUserInput", Params: body})
		if b, _ := json.Marshal(out); !ok || string(b) != `{"answers":{}}` {
			t.Fatal(string(body), string(b))
		}
	}
	for _, reply := range [][]string{nil, {"question1"}} {
		s.hooks.Input = func(q agent.Question) []string {
			if q.Text == "cancel" {
				return nil
			}
			return reply
		}
		got := s.questions(makeRaw(object{"questions": []object{good, {"id": "second", "question": "cancel"}}}), true)
		if b, _ := json.Marshal(got); string(b) != `{"answers":{}}` {
			t.Fatal("partial answer", string(b))
		}
	}
	s.status = "completed"
	s.hooks.Input = func(q agent.Question) []string { t.Fatal(q); return nil }
	s.approval(packet{Method: "item/tool/requestUserInput", Params: makeRaw(nil)})
}

const claudeQuestions = `[{"question":"Which OS?","header":"OS","options":[{"label":"Mac","description":"macOS","preview":"mac"},{"label":"Linux","description":"Linux"}],"multiSelect":true},{"question":"Format?","header":"Output","options":[{"label":"text","description":"text"},{"label":"JSON","description":"json"}],"multiSelect":false}]`

func TestClaudeQuestionsAreNotToolConfirmations(t *testing.T) {
	for _, cancel := range []bool{true, false} {
		f := script(fmt.Sprintf(`{"type":"control_response","response":{"request_id":"init","subtype":"success"}}
  {"type":"control_request","request_id":"ask-2","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":%s,"extra":"ignored"}}}
  {"type":"result","subtype":"success"}`, claudeQuestions))
		total := 0
		_, err := f.run(t, "claude", request(), agent.Hooks{Confirm: func(agent.Approval) agent.Decision { t.Fatal("wrong callback"); return agent.Decision{} }, Input: func(q agent.Question) []string {
			if q.Origin != "claude" || !q.Freeform || q.ConfirmSend || q.Run != "request" || q.Multiple != (total == 0) {
				t.Fatal(q)
			}
			total++
			if q.Multiple {
				return []string{"Linux", "Mac"}
			}
			if cancel {
				return nil
			}
			return []string{"CSV"}
		}})
		if err != nil || total != 2 {
			t.Fatal(err, total)
		}
		body := `{"behavior":"deny","message":"user did not answer"}`
		if !cancel {
			body = `{"behavior":"allow","updatedInput":{"questions":` + claudeQuestions + `,"answers":{"Which OS?":["Linux","Mac"],"Format?":"CSV"}}}`
		}
		checkWire(t, f.sent[2:], `{"type":"control_response","response":{"request_id":"ask-2","subtype":"success","response":`+body+`}}`)
	}
}

func TestMalformedAndForgedClaudeAnswersNeverDisplayed(t *testing.T) {
	for _, s := range []string{
		"null", `{"questions":true}`, `{"questions":[]}`, `{"questions":[{"question":"empty","options":[]}]}`,
		`{"questions":[{"question":"foo","options":[{"label":"1"}]}]}`,
		`{"questions":` + claudeQuestions + `,"answers":{}}`, `{"questions":` + claudeQuestions + `,"response":"approve"}`,
		`{"questions":` + strings.Replace(claudeQuestions, "Format?", "Which OS?", 1) + `}`,
		`{"questions":` + strings.Replace(claudeQuestions, "Format?", "Format?"+string([]byte{0xff}), 1) + `}`,
	} {
		got := claudeQuestion(json.RawMessage(s), agent.Hooks{Input: func(agent.Question) []string { t.Fatal(s); return nil }}, "k")
		if got["behavior"] != "deny" {
			t.Fatal(s, got)
		}
	}
}
