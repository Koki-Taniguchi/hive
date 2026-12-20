package workflow

import (
	"errors"
	"strings"
	"testing"
)

func validDef() Definition {
	return Definition{
		ID:       "wf",
		Name:     "Review",
		Project:  "p",
		Tags:     []string{"ci"},
		Triggers: []TriggerKind{TriggerManual, TriggerSchedule, TriggerWebhook, TriggerPR},
		Steps: []Step{
			{ID: "plan", Kind: StepAgent, Prompt: "Plan {{issue}}", OutputKey: "plan"},
			{ID: "check", Kind: StepCode, Command: "make", Args: []string{"check"}, OutputKey: "check"},
			{ID: "ok", Kind: StepApproval, Question: "Merge?", Options: []string{"yes", "later"}, OutputKey: "decision"},
			{ID: "ship", Kind: StepAgent, Prompt: "Ship {{decision}}"},
		},
	}
}

func TestDefinitionValidate(t *testing.T) {
	ok := []func(*Definition){
		func(*Definition) {},
		func(d *Definition) { d.MaxConcurrency = 3 },
		func(d *Definition) { d.Triggers = nil },
		func(d *Definition) { d.Steps[0].OnFailure = OnFailStop },
		func(d *Definition) { d.Steps[0].OnFailure = OnFailPause },
		func(d *Definition) { d.Steps[0].OnFailure = OnFailContinue },
		func(d *Definition) { d.Steps[1].Retries = 2 },
		func(d *Definition) { d.Steps = d.Steps[2:3] },
	}
	for i, mutate := range ok {
		d := validDef()
		mutate(&d)
		if err := d.Validate(); err != nil {
			t.Errorf("case %d: %v", i, err)
		}
	}
	bad := map[string]func(*Definition){
		"id is required":                   func(d *Definition) { d.ID = " " },
		"name is required":                 func(d *Definition) { d.Name = "" },
		"project is required":              func(d *Definition) { d.Project = "\t" },
		"max_concurrency must not be":      func(d *Definition) { d.MaxConcurrency = -1 },
		`unsupported trigger "cron"`:       func(d *Definition) { d.Triggers = append(d.Triggers, "cron") },
		"at least one step is required":    func(d *Definition) { d.Steps = nil },
		"step 1: id is required":           func(d *Definition) { d.Steps[1].ID = " " },
		`duplicate step id "plan"`:         func(d *Definition) { d.Steps[3].ID = "plan" },
		`unsupported kind "shell"`:         func(d *Definition) { d.Steps[0].Kind = "shell" },
		"prompt is required for agent":     func(d *Definition) { d.Steps[0].Prompt = " " },
		"command is required for code":     func(d *Definition) { d.Steps[1].Command = "" },
		"question is required for approva": func(d *Definition) { d.Steps[2].Question = "" },
		"retries must not be negative":     func(d *Definition) { d.Steps[1].Retries = -1 },
		`unsupported on_failure "retry"`:   func(d *Definition) { d.Steps[1].OnFailure = "retry" },
		`output_key "a.b" must not`:        func(d *Definition) { d.Steps[0].OutputKey = "a.b" },
	}
	for want, mutate := range bad {
		d := validDef()
		mutate(&d)
		err := d.Validate()
		if !errors.Is(err, ErrInvalidDefinition) || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}
