package provider

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name string
		want agent.Capabilities
	}{
		{"codex", agent.Capabilities{Models: true, Plan: true, Steer: true, Questions: true, Limits: true}},
		{"claude", agent.Capabilities{Models: true, Plan: true, Questions: true, Limits: true}},
		{"pi", agent.Capabilities{Models: true, Steer: true}}, {"agy", agent.Capabilities{Models: true, Limits: true}},
		{"antigravity", agent.Capabilities{Models: true, Limits: true}},
	} {
		c, e := New(nil, nil).Resolve(tc.name, "")
		if e != nil || c.Capabilities != tc.want || Capabilities(tc.name) != tc.want || (c.ReadLimits != nil) != tc.want.Limits || (c.ReadModels != nil) != tc.want.Models {
			t.Fatal(tc.name, c, e)
		}
	}
	if Capabilities("") != Capabilities("codex") || Capabilities("else") != (agent.Capabilities{}) {
		t.Fatal("wrong capability fallback")
	}
}
func TestRefuseInvalidPlanBeforeLaunch(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    agent.Request
	}{
		{"pi", request()}, {"agy", request()}, {"codex", agent.Request{Servers: &agent.ToolSet{}}}, {"codex", agent.Request{Permission: policy.Auto}}, {"claude", agent.Request{Permission: policy.Bypass}},
		{"codex", agent.Request{Delegate: new(agent.Delegate)}}, {"claude", agent.Request{Upstreams: &agent.Upstreams{}}}, {"claude", agent.Request{ResumeID: "saved"}},
	} {
		tc.r.Plan = true
		f := script("")
		if _, err := f.run(t, tc.name, tc.r, agent.Hooks{}); err == nil || f.calls != 0 {
			t.Fatal(tc)
		}
	}
}

const planIntro = `{"id":1,"result":{}}
 {"id":2,"result":{"data":[{"name":"Default","mode":"default"},{"name":"Plan","mode":"plan","reasoning_effort":"medium"}]}}
 {"id":3,"result":{"config":{"features":{"hooks":false,"plugins":false,"apps":false,"skill_mcp_dependency_install":false},"mcp_servers":{"abc":{"url":"private"},"hive":{"command":"never"}}}}}
 {"id":4,"result":{"model":"actual","approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"n","ephemeral":true,"path":null}}}`
const planStart = planIntro + `{"id":5,"result":{"turn":{"id":"t"}}}`
const planEnd = `{"method":"turn/completed","params":{"threadId":"n","turn":{"id":"t","status":"completed"}}}`

func TestCodexPlanRequiresAdvertisedPresetAndModel(t *testing.T) {
	r := request()
	r.Plan = true
	r.Context = "sensitive"
	for _, pair := range [][2]string{
		{`"id":3,`, `"id":3,"error":{"code":-1},`}, {`"mcp_servers"`, `"bogus"`}, {`"hooks":false`, `"hooks":true`}, {`"plugins":false`, `"plugins":null`}, {`"apps":false`, `"no_apps":false`}, {`"skill_mcp_dependency_install":false`, `"skill_mcp_dependency_install":true`},
		{`"mode":"plan"`, `"mode":"other"`}, {`"name":"Plan"`, `"name":"  "`}, {`"reasoning_effort":"medium"`, `"reasoning_effort":""`},
		{`"model":"actual"`, `"model":" "`}, {`"id":2,`, `"id":2,"error":{"code":-32600},`}, {`"readOnly"`, `"workspaceWrite"`},
	} {
		f := script(strings.Replace(planIntro, pair[0], pair[1], 1))
		if _, err := f.run(t, "codex", r, agent.Hooks{}); err == nil || errors.Is(err, io.EOF) || len(f.sent) > 5 {
			t.Fatal(pair, err, f.sent)
		}
		for _, p := range f.sent {
			if p["method"] == "thread/inject_items" || p["method"] == "turn/start" {
				t.Fatal(p)
			}
		}
	}
	f := script(strings.Replace(planIntro, `"reasoning_effort":"medium"`, `"reasoning_effort":null`, 1))
	if _, err := f.run(t, "codex", r, agent.Hooks{}); !errors.Is(err, io.EOF) || len(f.sent) != 6 || f.sent[5]["method"] != "thread/inject_items" {
		t.Fatal(f.sent, err)
	}
}
func TestCodexPlanning(t *testing.T) {
	r := request()
	r.Plan = true
	f := script(planStart + `
 {"id":11,"method":"item/commandExecution/requestApproval","params":{"threadId":"n","turnId":"t","command":"x"}}
 {"id":12,"method":"item/tool/requestUserInput","params":{"threadId":"n","turnId":"t","itemId":"q","isBlocking":true,"questions":[{"id":"k","header":"Kind","question":"What?"}]}}
 {"method":"item/completed","params":{"threadId":"n","turnId":"t","item":{"type":"agentMessage","id":"a","text":"thinking"}}}
 {"method":"item/plan/delta","params":{"threadId":"n","turnId":"t","itemId":"p","delta":"old draft"}}
 {"method":"item/completed","params":{"threadId":"n","turnId":"t","item":{"type":"plan","id":"p","text":"提案"}}}
 {"method":"item/completed","params":{"threadId":"n","turnId":"t","item":{"type":"plan","id":"p","text":"other"}}}` + planEnd)
	var b strings.Builder
	out, err := f.run(t, "codex", r, agent.Hooks{Text: func(s string) { b.WriteString(s) }, Confirm: func(agent.Approval) agent.Decision { t.Fatal("asked to approve"); return agent.Decision{Allow: true} }, Input: func(q agent.Question) []string { return []string{"simple"} }})
	if err != nil || out.Text != "thinking\n\n提案" || out.Text != b.String() || out.FinalText() != "提案" || out.Session != "" {
		t.Fatal(out, b.String(), err)
	}
	if !slices.Equal(f.launch.Args, append(temporaryCodexArgs(), "-c", "features.hooks=false", "-c", "features.plugins=false", "-c", "features.apps=false", "-c", "features.skill_mcp_dependency_install=false")) {
		t.Fatal(f.launch.Args)
	}
	checkWire(t, f.sent, `
 {"id":1,"method":"initialize","params":{"clientInfo":{"name":"hive","version":"0.1.0"},"capabilities":{"experimentalApi":true}}}
 {"method":"initialized","params":{}}
 {"id":2,"method":"collaborationMode/list","params":{}}
 {"id":3,"method":"config/read","params":{"cwd":"/workspace","includeLayers":false}}
 {"id":4,"method":"thread/start","params":{"config":{"mcp_servers":{"abc":{"enabled":false},"hive":{"enabled":false}}},"cwd":"/workspace","ephemeral":true,"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":"read-only"}}
 {"id":5,"method":"turn/start","params":{"threadId":"n","input":[{"type":"text","text":"offline probe"}],"summary":"auto","collaborationMode":{"mode":"plan","settings":{"model":"actual","reasoning_effort":"medium","developer_instructions":null}}}}
 {"id":11,"result":{"decision":"decline"}}
 {"id":12,"result":{"answers":{"k":{"answers":["simple"]}}}}`)
}
func TestProposalBoundaries(t *testing.T) {
	s := codexTurn{streamed: map[string]bool{}, out: &answer{}}
	for _, item := range []codexItem{{Text: "missing id"}, {ID: "1", Text: " "}, {ID: "1", Text: "yes"}, {ID: "2", Text: "yes"}, {ID: "1", Text: "repeat"}} {
		if err := s.proposal(item); err != nil {
			t.Fatal(err)
		}
	}
	if s.out.body.String() != "yes" {
		t.Fatal(s.out)
	}
	if err := s.proposal(codexItem{ID: "3", Text: strings.Repeat("a", maxReply-4)}); err == nil || s.out.body.Len() != 3 {
		t.Fatal(err)
	}
	for _, kind := range []string{"plan", "agentMessage"} {
		r := request()
		r.Plan = true
		f := script(planStart + `{"method":"item/completed","params":{"threadId":"n","turnId":"t","item":{"type":"` + kind + `","id":"a","text":"` + strings.Repeat("x", maxReply+1) + `"}}}` + planEnd)
		if _, err := f.run(t, "codex", r, agent.Hooks{}); err == nil || !strings.Contains(err.Error(), "1 MiB") {
			t.Fatal(err)
		}
	}
}
func TestClaudePlanOnlyAllowsQuestions(t *testing.T) {
	r := request()
	r.Plan = true
	const init = `{"type":"control_response","response":{"subtype":"success","request_id":"init"}}
 {"type":"system","subtype":"init","permissionMode":"plan"}`
	f := script(init + `
 {"type":"control_request","request_id":"x","request":{"subtype":"can_use_tool","tool_name":"ExitPlanMode","input":{}}}
 {"type":"control_request","request_id":"q","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":` + claudeQuestions + `}}}
 {"type":"result","subtype":"success","result":"proposal"}`)
	count := 0
	out, err := f.run(t, "claude", r, agent.Hooks{Confirm: func(agent.Approval) agent.Decision { t.Fatal("tool approval"); return agent.Decision{} }, Input: func(q agent.Question) []string { count++; return []string{q.Options[0].Label} }})
	if err != nil || out.Text != "proposal" || count != 2 {
		t.Fatal(out, err, count)
	}
	if !slices.Equal(f.launch.Args, []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose", "--permission-prompt-tool", "stdio", "--permission-mode", "plan", "--thinking-display", "summarized", "--tools", "Read,Grep,Glob,AskUserQuestion", "--strict-mcp-config", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--no-session-persistence"}) {
		t.Fatal(f.launch.Args)
	}
	for i, want := range []string{"deny", "allow"} {
		if f.sent[i+2]["response"].(object)["response"].(object)["behavior"] != want {
			t.Fatal(f.sent)
		}
	}
	f = script(strings.Replace(init, `"plan"`, `"default"`, 1) + `{"type":"result","subtype":"success"}`)
	if _, err := f.run(t, "claude", r, agent.Hooks{}); err == nil {
		t.Fatal("ignored wrong mode")
	}
}

func TestPlanNotificationsCannotSurfaceOtherItems(t *testing.T) {
	const event = `{"method":"item/completed","params":{"threadId":"%s","turnId":"%s","item":{"type":"%s","id":"id","text":"not public"}}}`
	for _, plan := range []bool{true, false} {
		r := request()
		r.Plan = plan
		data := activityCodexOpen + fmt.Sprintf(event, "native-id", "T", "plan") + activityCodexEnd
		if plan {
			data = planStart + fmt.Sprintf(event, "n", "t", "reasoning") + planEnd
		}
		if out, e := script(data).run(t, "codex", r, agent.Hooks{}); e != nil || out.Text != "" {
			t.Fatal(out, e)
		}
	}
}

func TestAlreadyStreamedPlanIsMarkedWithoutDuplication(t *testing.T) {
	s := codexTurn{streamed: map[string]bool{}, out: &answer{}}
	s.out.body.WriteString("progress and plan")
	if err := s.proposal(codexItem{ID: "x", Text: "plan"}); err != nil || s.out.body.String() != "progress and plan" || s.out.FinalOffset != len("progress and ") {
		t.Fatal(s.out, err)
	}
}

func TestPlanDiscoveryKeepsTheFailingMethod(t *testing.T) {
	for i, method := range []string{"collaborationMode/list", "config/read"} {
		data := strings.Replace(planIntro, fmt.Sprintf(`"id":%d,`, 2+i), fmt.Sprintf(`"id":%d,"error":{"code":-32601},`, 2+i), 1)
		r := request()
		r.Plan = true
		_, err := script(data).run(t, "codex", r, agent.Hooks{})
		var f rpcFailure
		if !errors.As(err, &f) || f.Method != method || f.Code != -32601 {
			t.Fatal(err)
		}
	}
	data := strings.Replace(planIntro, `"medium"`, `" "`, 1)
	r := request()
	r.Plan = true
	if _, e := script(data).run(t, "codex", r, agent.Hooks{}); e == nil || errors.Is(e, io.EOF) {
		t.Fatal(e)
	}
}
