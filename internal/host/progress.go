package host

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const maxActions = 40

type action struct {
	item  activity.Item
	label string
}

// observe keeps the checklist and the latest calls for side questions. Labels
// are those of the saved record, so this holds no raw command or output. Only
// a child has hive's own summary, which includes the start of its task.
func (s *stream) observe(e activity.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Delta {
		if e.Tool == "update_steps" {
			if steps, ok := activity.DecodeSteps(e.Output); ok {
				s.steps = steps
			}
		}
		return
	}
	h := e.Heading
	if h == (activity.Heading{}) && e.Item.Kind == activity.Delegate {
		h.Subject = e.Input
	}
	a := action{e.Item.Clone(), strings.Join(strings.Fields(fmt.Sprintf("%s %s %s %s", e.Agent, e.Item.Kind, h.Tool, h.Subject)), " ")}
	i := slices.IndexFunc(s.actions, func(a action) bool {
		return a.item.Number == e.Item.Number && a.item.Kind == e.Item.Kind
	})
	if i >= 0 {
		// A child that fell back to another target numbers its calls again.
		if h == (activity.Heading{}) && e.Item.State != activity.Running {
			a.label = s.actions[i].label
		}
		s.actions[i] = a
		return
	}
	if len(s.actions) == maxActions {
		s.actions = slices.Delete(s.actions, 0, 1)
	}
	s.actions = append(s.actions, a)
}

// progress reports the active run of a thread, if this host owns it.
func (l *Local) progress(thread string) usecase.Progress {
	l.mu.Lock()
	var run domain.Effect
	var live *stream
	for effect, handle := range l.running {
		if effect.Thread == thread {
			run, live = effect, handle.stream
		}
	}
	l.mu.Unlock()
	if live == nil {
		return usecase.Progress{}
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	p := usecase.Progress{Run: run.Key, Reply: live.body.String(), Steps: slices.Clone(live.steps)}
	for _, a := range live.actions {
		state := string(a.item.State)
		if a.item.ExitCode != nil && *a.item.ExitCode != 0 {
			state += fmt.Sprintf(" (exit %d)", *a.item.ExitCode)
		}
		p.Actions = append(p.Actions, a.label+": "+state)
	}
	return p
}
