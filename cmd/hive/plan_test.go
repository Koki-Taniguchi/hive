package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestPlanPersistsOnlyInHive(t *testing.T) {
	w := setup(t)
	for _, args := range []string{
		"thread start --request-id root --json --permission-mode plan first",
		"-c --output-format json -p next",
		"thread send --json root again",
		"-r root -p --permission-mode=plan --json more",
		"-c --permission-mode default -p --json go",
		"-c -p --json left",
	} {
		parts := strings.Fields(args)
		text := parts[len(parts)-1]
		want := text != "go" && text != "left"
		raw := w.run(t, "", 0, parts...)
		var res usecase.Outcome
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			t.Fatal(raw, err)
		}
		v := res.Turn
		if v.Plan != want || v.Reply.Session != "" || v.Prompt != text || strings.Contains(raw, agent.PlanGuide) || v.Reply.Text != map[bool]string{true: "plan for ", false: "echo "}[want]+text {
			t.Fatal(args, v)
		}
		status := w.run(t, "", 0, "thread", "status", "root")
		if strings.Contains(status, "Mode        plan") != want {
			t.Fatal(args, status)
		}
	}
	if text := w.run(t, "", 0, "thread", "show", "root"); strings.Count(text, "codex plan /") != 4 {
		t.Fatal(text)
	}
	w.run(t, "", 1, "--provider", "agy", "--permission-mode", "plan", "-p", "no")
	w.run(t, "", 1, "thread", "start", "--provider", "pi", "--permission-mode", "plan", "no")
}
