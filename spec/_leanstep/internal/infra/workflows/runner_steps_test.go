package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/workflow"
	"github.com/Koki-Taniguchi/leanstep"
)

type runnerEvent struct {
	name string
	ok   bool
}

func (e runnerEvent) MarshalJSON() ([]byte, error) {
	switch e.name {
	case "answer":
		return json.Marshal(map[string]any{"user": map[string]any{"e": map[string]any{"answer": map[string]any{"approved": e.ok}}}})
	case "pause", "resume", "cancel":
		return json.Marshal(map[string]any{"user": map[string]any{"e": e.name}})
	case "done":
		return json.Marshal(map[string]any{"done": map[string]any{"ok": e.ok}})
	}
	return json.Marshal(e.name)
}

type runnerView struct {
	State   string `json:"state"`
	Pos     int    `json:"pos"`
	Tries   int    `json:"tries"`
	Working bool   `json:"working"`
	Turns   int    `json:"turns"`
}

// receipts plays the agent and what the journal does for each key: it starts one
// turn, says so while that turn is running, and keeps its result.
type receipts struct {
	mu    sync.Mutex
	turns map[string]*turn
	now   *turn // of the step that is executed
	crash context.CancelFunc
	calls int
	err   error
}

type turn struct {
	ended chan struct{}
	ok    bool
}

type crashKey struct{}

func (j *receipts) Dispatch(ctx context.Context, req automation.DispatchRequest) (automation.DispatchResult, error) {
	j.mu.Lock()
	if j.calls++; j.calls > 1 {
		j.err = errors.New("two steps at the same time")
	}
	now, known := j.turns[req.Key]
	if !known {
		now = &turn{ended: make(chan struct{})}
		j.turns[req.Key] = now
	}
	j.now, j.crash = now, ctx.Value(crashKey{}).(context.CancelFunc)
	j.mu.Unlock()
	defer func() {
		j.mu.Lock()
		j.calls--
		j.mu.Unlock()
	}()
	if known {
		select {
		case <-now.ended:
		default:
			return automation.DispatchResult{Running: true}, nil
		}
	}
	select {
	case <-now.ended:
	case <-ctx.Done():
		return automation.DispatchResult{}, ctx.Err()
	}
	if now.ok {
		return automation.DispatchResult{}, nil
	}
	return automation.DispatchResult{Failure: "no"}, nil
}

func TestRunnerSteps(t *testing.T) {
	stages := []string{"work:1:pause", "approval", "work:0:fail"}
	def := workflow.Definition{ID: "wf", Name: "wf", Project: "/p"}
	for i, s := range stages {
		step := workflow.Step{ID: strconv.Itoa(i), Kind: workflow.StepApproval, Question: "ok?"}
		if part := strings.Split(s, ":"); part[0] == "work" {
			retries, _ := strconv.Atoi(part[1])
			step = workflow.Step{ID: step.ID, Kind: workflow.StepAgent, Prompt: "x", Retries: retries, OnFailure: workflow.FailurePolicy(part[2])}
		}
		def.Steps = append(def.Steps, step)
	}
	events := []runnerEvent{{"done", true}, {"done", true}, {"done", false}, {"answer", true}, {"answer", true}, {"answer", false}, {"pause", false}, {"resume", false}, {"recover", false}, {"crash", false}, {"cancel", false}}
	leanstep.Random(t, leanstep.Start(t, append([]string{"runner"}, stages...)...), 1, 200, func(r *rand.Rand) []runnerEvent {
		out := make([]runnerEvent, 1+r.IntN(10))
		for i := range out {
			out[i] = events[r.IntN(len(events))]
		}
		return out
	}, func(events []runnerEvent) (out []runnerView, err error) {
		synctest.Test(t, func(t *testing.T) { out, err = replay(t, def, events) })
		return out, err
	})
}

func replay(t *testing.T, def workflow.Definition, events []runnerEvent) (out []runnerView, err error) {
	store := NewStore(t.TempDir())
	if _, err := store.SaveDefinition(t.Context(), def, time.Now()); err != nil {
		return nil, err
	}
	agent := &receipts{turns: map[string]*turn{}}
	all, stop := context.WithCancel(t.Context())
	defer func() {
		stop()
		synctest.Wait()
	}()
	// Every command is a process with a runner of its own.
	process := func(work func(context.Context, Runner) error) {
		ctx, crash := context.WithCancel(all)
		go func() {
			defer crash()
			err := work(context.WithValue(ctx, crashKey{}, crash), Runner{Store: store, Dispatch: agent})
			if err != nil && ctx.Err() == nil && !errors.Is(err, workflow.ErrInvalidTransition) {
				agent.mu.Lock()
				agent.err = err
				agent.mu.Unlock()
			}
		}()
		time.Sleep(2 * lookInterval) // also over the short waits for a file lock
		synctest.Wait()
	}
	process(func(ctx context.Context, r Runner) error {
		_, err := r.Start(ctx, def.ID, "", nil)
		return err
	})
	runs, err := store.ListRuns("")
	if err != nil || len(runs) != 1 {
		return nil, errors.Join(err, errors.New("no run"))
	}
	id := runs[0].ID
	// Between two events, whoever has the run executes a step.
	working := func() bool {
		release, err := store.claim(id)
		if err == nil {
			release()
		}
		return errors.Is(err, private.ErrLocked)
	}
	for _, e := range events {
		switch e.name {
		case "done":
			if working() {
				agent.now.ok = e.ok
				close(agent.now.ended)
			}
		case "crash":
			if working() {
				agent.crash()
			}
		default:
			process(func(ctx context.Context, r Runner) (err error) {
				switch e.name {
				case "answer":
					_, err = r.Approve(ctx, id, e.ok, "yes")
				case "pause":
					_, err = r.Pause(ctx, id)
				case "resume":
					_, err = r.Resume(ctx, id)
				case "cancel":
					_, err = r.Cancel(ctx, id)
				case "recover":
					_, err = r.RecoverInterrupted(ctx)
				}
				return err
			})
		}
		time.Sleep(2*lookInterval + time.Millisecond)
		synctest.Wait()
		run, _, err := store.GetRun(id)
		if err = errors.Join(err, agent.err); err != nil {
			return nil, err
		}
		v := runnerView{State: strings.TrimSuffix(string(run.Status), "_approval"), Pos: run.CurrentStep, Working: working(), Turns: len(agent.turns)}
		if run.CurrentStep < len(def.Steps) {
			v.Tries = workflow.Attempt(run, def.Steps[run.CurrentStep].ID) - 1
		}
		out = append(out, v)
	}
	return out, nil
}
