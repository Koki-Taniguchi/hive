package workflow

import (
	"encoding/json"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/leanstep"
)

type flowEvent struct {
	name  string
	stage int
	ok    bool
}

func (e flowEvent) MarshalJSON() ([]byte, error) {
	switch e.name {
	case "result":
		return json.Marshal(map[string]any{"result": map[string]any{"stage": e.stage, "ok": e.ok}})
	case "answer":
		return json.Marshal(map[string]any{"answer": map[string]any{"approved": e.ok}})
	}
	return json.Marshal(e.name)
}

type flowView struct {
	State string `json:"state"`
	Pos   int    `json:"pos"`
	Tries int    `json:"tries"`
	Next  string `json:"next"`
}

func definition(t *testing.T, stages []string) Definition {
	t.Helper()
	def := Definition{ID: "wf", Name: "wf", Project: "/p"}
	for i, s := range stages {
		step := Step{ID: strconv.Itoa(i), Kind: StepApproval, Question: "ok?"}
		if part := strings.Split(s, ":"); part[0] == "work" {
			retries, err := strconv.Atoi(part[1])
			if err != nil {
				t.Fatal(err)
			}
			step = Step{ID: step.ID, Kind: StepAgent, Prompt: "x", Retries: retries, OnFailure: FailurePolicy(strings.Replace(part[2], "skip", "continue", 1))}
		}
		def.Steps = append(def.Steps, step)
	}
	return def
}

func TestFlowSteps(t *testing.T) {
	for _, stages := range [][]string{
		{"work:1:pause", "approval", "work:0:skip"},
		{"approval", "approval", "work:1:fail"},
		{"work:0:skip", "work:0:fail"},
	} {
		def := definition(t, stages)
		replay := func(events []flowEvent) (out []flowView, err error) {
			run, err := StartRun(def, "run", "", nil, 0, t0)
			if err != nil {
				return nil, err
			}
			for _, e := range events {
				// A refused event returns the run as it was.
				switch e.name {
				case "result":
					res := StepResult{Output: "x"}
					if !e.ok {
						res.Err = "no"
					}
					run, _ = ApplyStepResult(def, run, e.stage, res, t0)
				case "answer":
					run, _ = ResolveApproval(def, run, e.ok, "yes", t0)
				case "pause":
					run, _ = PauseRun(run, t0)
				case "resume":
					run, _ = ResumeRun(run, t0)
				case "cancel":
					run, _ = CancelRun(run, t0)
				case "fail":
					run, _ = FailRun(run, "no", t0)
				}
				_, _, action := NextAction(def, run)
				v := flowView{State: strings.TrimSuffix(string(run.Status), "_approval"), Pos: run.CurrentStep, Next: strings.TrimSuffix(string(action), "_approval")}
				if run.CurrentStep < len(def.Steps) {
					v.Tries = Attempt(run, def.Steps[run.CurrentStep].ID) - 1
				}
				out = append(out, v)
			}
			return out, nil
		}
		events := []flowEvent{{name: "answer", ok: true}, {name: "answer"}, {name: "pause"}, {name: "resume"}, {name: "cancel"}, {name: "fail"}}
		for i := range def.Steps {
			events = append(events, flowEvent{"result", i, true}, flowEvent{"result", i, false})
		}
		model := leanstep.Start(t, append([]string{"flow"}, stages...)...)
		leanstep.All(t, model, 3, events, replay)
		leanstep.Random(t, model, 1, 5000, func(r *rand.Rand) []flowEvent {
			out := make([]flowEvent, 1+r.IntN(14))
			for i := range out {
				// Fewer of those that end the run.
				if out[i] = events[r.IntN(len(events))]; out[i].name == "cancel" || out[i].name == "fail" {
					out[i] = events[r.IntN(len(events))]
				}
			}
			return out
		}, replay)
	}
}
